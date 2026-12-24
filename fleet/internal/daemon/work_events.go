package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

const (
	// workAsked bounds one question of the pass.
	workAsked = 5 * time.Second
	// workRest is how long one that failed waits before it is asked again;
	// it doubles up to workRestMax.
	workRest    = time.Minute
	workRestMax = 30 * time.Minute
	// workAway is how many unanswered questions end a pass. Those rest then,
	// so the next pass gets to the others.
	workAway = 4
	// workKept is how long after a task closed its events are still sent.
	workKept = 14 * 24 * time.Hour
	// noteKey starts the key of an agent's own note.
	noteKey     = "note-"
	startKey    = "start"
	receiptKey  = "receipt-"
	maxWorkNote = 1500
)

// workTimes is what the pass remembers of a task while fleetd runs.
type workTimes struct {
	looked  time.Time // its item was last read
	beat    time.Time // KARMAX last heard it is alive
	noticed time.Time // its agent was last told of changed facts
	joined  string    // the item its own was joined into, once that was found to be of its company
	rests   map[string]workResting
}

// workResting is a question that failed.
type workResting struct {
	at   time.Time
	rest time.Duration
}

var errResting = errors.New("KARMAX is not asked again yet")

func (f *Fleet) workTimes(task string) *workTimes {
	if f.work.tasks == nil {
		f.work.tasks = map[string]*workTimes{}
	}
	tt := f.work.tasks[task]
	if tt == nil {
		tt = &workTimes{rests: map[string]workResting{}}
		f.work.tasks[task] = tt
	}
	return tt
}

// tryWork asks KARMAX one thing for a task. Each thing rests on its own after
// it failed, so that one KARMAX refuses holds up neither the task's others
// nor another task. What asking again cannot change comes back, and does not
// rest.
func (f *Fleet) tryWork(ctx context.Context, task, what string, now time.Time, ask func(ctx context.Context) error) error {
	tt := f.workTimes(task)
	r, failed := tt.rests[what]
	if since := now.Sub(r.at); f.work.away >= workAway || failed && since >= 0 && since < r.rest {
		return errResting
	}
	ctx, cancel := context.WithTimeout(ctx, workAsked)
	defer cancel()
	err := ask(ctx)
	if err == nil || settled(err) {
		delete(tt.rests, what)
		return err
	}
	if errors.Is(err, outbound.ErrWorkAway) || errors.Is(err, context.DeadlineExceeded) {
		f.work.away++
	}
	tt.rests[what] = workResting{at: now, rest: min(max(r.rest*2, workRest), workRestMax)}
	if !errors.Is(err, outbound.ErrWorkOff) && !errors.Is(err, outbound.ErrWorkMissing) {
		f.Log("work: %s: %s: %v", task, what, err)
	}
	return err
}

// startWork starts a pass beside the tick, unless one is still running.
func (f *Fleet) startWork(now time.Time) {
	if f.work.rec == nil || !f.work.pass.TryLock() {
		return
	}
	if !f.goPass(&f.work.wg, func(ctx context.Context) {
		defer f.work.pass.Unlock()
		f.workPass(ctx, now)
	}) {
		f.work.pass.Unlock()
	}
}

// workPass brings KARMAX up to date with the tasks, from the ledger alone: a
// fleetd that was stopped, or a KARMAX that was away, only makes it later.
// The caller holds f.work.pass.
func (f *Fleet) workPass(ctx context.Context, now time.Time) {
	f.work.away = 0
	ts, err := f.db.WorkTasks(now.Add(-workKept))
	if err != nil {
		f.Log("work: ledger: %v", err)
		return
	}
	left, err := f.db.LeftItems()
	if err != nil {
		f.Log("work: ledger: %v", err)
	}
	live := map[string]bool{}
	for _, t := range ts {
		live[t.ID] = true
		if ctx.Err() == nil {
			f.workTask(ctx, t, now)
		}
	}
	for _, l := range left {
		live[l.Task] = true
		if ctx.Err() == nil {
			f.leaveItem(ctx, l, now)
		}
	}
	for id := range f.work.tasks {
		if !live[id] {
			delete(f.work.tasks, id)
		}
	}
}

// workTask is the pass for one task. Each of its parts fails alone.
func (f *Fleet) workTask(ctx context.Context, t ledger.Task, now time.Time) {
	if t.Work == nil || !t.AdminWork {
		return
	}
	briefed, err := f.db.Briefed(t.ID)
	if err != nil {
		f.logWork(t.ID, err)
		return
	}
	w, open := *t.Work, t.Closed.IsZero()
	onItem := w.Item != "" && w.Link != ledger.LinkRefused
	owned := func() bool { return onItem && (w.Own == ledger.OwnYes || w.Own == ledger.OwnUnknown) }
	if !briefed { // nothing began: no trace on the item but the claim, given up
		if !open && owned() {
			f.giveUp(ctx, t, now)
		}
		return
	}
	linked := onItem && w.Link == ledger.LinkOK
	if onItem && !linked {
		var l itemLink
		err := f.tryWork(ctx, t.ID, "link", now, func(ctx context.Context) error {
			l = f.link(ctx, f.workAsk(ctx, t.ID, w.Item, t.Repo), open)
			return l.err
		})
		if err == nil {
			if w, err = f.db.TaskWork(t.ID); err != nil {
				f.logWork(t.ID, err)
				return
			}
			linked, onItem = l.state == ledger.LinkOK, l.state == ledger.LinkOK
			if open && (!onItem || w.Own == ledger.OwnOther) {
				f.tellAgent(ctx, t, l.line, now) // its brief could not say so
			}
		}
	}
	f.queueEvents(t, w, onItem, now)
	evs, err := f.db.UnsentWorkEvents(t.ID)
	f.logWork(t.ID, err)
	var notes []ledger.WorkEvent
	for _, e := range evs {
		if strings.HasPrefix(e.Key, receiptKey) {
			f.sendReceipt(ctx, t, w, e, now)
		} else {
			notes = append(notes, e)
		}
	}
	if !linked {
		return
	}
	if open {
		f.beatItem(ctx, t, w, now) // work_watch.go
	}
	tt := f.workTimes(t.ID)
	if len(notes) > 0 || open && due(&tt.looked, watchEvery, now) {
		var v outbound.WorkView
		same := false
		if err := f.tryWork(ctx, t.ID, "item", now, func(ctx context.Context) (err error) {
			v, same, err = f.lookItem(ctx, t, w)
			return err
		}); err == nil {
			if !same { // joined into another company's
				f.logWork(t.ID, f.db.SetTaskLink(t.ID, ledger.LinkRefused))
				if open {
					f.tellAgent(ctx, t, "Work item "+w.Item+" is no longer of the company this repository belongs to: this task is not on it any more. Leave the item alone.", now)
				}
				return
			}
			f.sendNotes(ctx, t, w, v, notes, now)
			if open {
				f.watchItem(ctx, t, w, v, now) // work_watch.go
			}
		}
	}
	if !open && owned() {
		f.giveUp(ctx, t, now)
	}
}

// lookItem reads a task's item. same is false when it was joined into one of
// another company than the task's repository.
func (f *Fleet) lookItem(ctx context.Context, t ledger.Task, w ledger.TaskWork) (v outbound.WorkView, same bool, err error) {
	v, err = f.readItem(ctx, w.Item)
	tt := f.workTimes(t.ID)
	if err != nil || v.Item.ID == w.Item || v.Item.ID == tt.joined || t.Repo == "" {
		return v, true, err
	}
	at, err := f.work.rec.Beat(ctx, f.workAsk(ctx, t.ID, w.Item, t.Repo))
	if err != nil || at != v.Item.Boundary {
		return v, false, err
	}
	tt.joined = v.Item.ID
	return v, true, nil
}

// giveUp ends a closed task's claim. The item stays open, with nobody.
func (f *Fleet) giveUp(ctx context.Context, t ledger.Task, now time.Time) {
	err := f.tryWork(ctx, t.ID, "release", now, func(ctx context.Context) error {
		return f.releaseItem(ctx, t.ID, t.Work.Item, "")
	})
	if err == nil || errors.Is(err, outbound.ErrWorkNoItem) {
		f.logWork(t.ID, f.db.SetTaskOwn(t.ID, ledger.OwnReleased, 0))
	}
}

// leaveItem gives up the claim on an item a task was on before it ran again
// on another.
func (f *Fleet) leaveItem(ctx context.Context, l ledger.LeftItem, now time.Time) {
	err := f.tryWork(ctx, l.Task, "leave "+l.Item, now, func(ctx context.Context) error {
		w, err := f.db.TaskWork(l.Task)
		if err != nil {
			return err
		}
		return f.releaseItem(ctx, l.Task, l.Item, w.Item)
	})
	if err == nil || errors.Is(err, outbound.ErrWorkNoItem) {
		f.logWork(l.Task, f.db.EndLeftItem(l))
	}
}

// releaseItem leaves an item with nobody if it is this task's alone, at the epoch
// it was seen at. on is the item the task is on now, which it keeps when both
// were joined into one.
func (f *Fleet) releaseItem(ctx context.Context, task, item, on string) error {
	v, err := f.readItem(ctx, item)
	if err != nil || !v.Item.Live() || !ownedBy(v.Item.Owner, task) || len(v.Item.Owner.Sessions) != 1 {
		return err
	}
	if on != "" {
		if now, err := f.readItem(ctx, on); err != nil || now.Item.ID == v.Item.ID {
			return err
		}
	}
	err = f.work.rec.Release(ctx, v.Item.ID, task, v.Item.Epoch)
	if errors.Is(err, outbound.ErrWorkRefused) {
		return fmt.Errorf("the item changed meanwhile: %v", err) // looked at again before it is settled
	}
	return err
}

// settled says asking again would change nothing.
func settled(err error) bool {
	return errors.Is(err, outbound.ErrWorkRefused) || errors.Is(err, outbound.ErrWorkNoItem)
}

// queueEvents files what the ledger says happened to a task. Each has a key,
// and a key is filed once.
func (f *Fleet) queueEvents(t ledger.Task, w ledger.TaskWork, onItem bool, now time.Time) {
	add := func(key, text string) { f.logWork(t.ID, f.db.AddWorkEvent(t.ID, key, f.redactSecrets(text), now)) }
	if w.PackHash != "" {
		add(receiptKey+w.PackHash, "")
	}
	if !onItem {
		return
	}
	add(startKey, fmt.Sprintf("Fleet task %s started on %s.", t.ID, t.Agent))
	if t.Branch != "" {
		add("branch-"+keyOf(t.Branch), fmt.Sprintf("Fleet task %s is on branch %s.", t.ID, clip(t.Branch, 200)))
	}
	if t.PR != "" {
		add("pr-"+keyOf(t.PR), fmt.Sprintf("Fleet task %s has the pull request %s.", t.ID, clip(t.PR, 300)))
	}
	if !t.Closed.IsZero() {
		add("finish", fmt.Sprintf("Fleet task %s ended: %s. The item stays as it is until its owner finishes it.", t.ID, clip(t.Outcome, 100)))
	}
}

func keyOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}

// sendReceipt tells KARMAX that a task was given its pack.
func (f *Fleet) sendReceipt(ctx context.Context, t ledger.Task, w ledger.TaskWork, e ledger.WorkEvent, now time.Time) {
	f.ended(t, e, now, f.tryWork(ctx, t.ID, "receipt", now, func(ctx context.Context) error {
		return f.work.rec.Confirm(ctx, outbound.WorkAsk{Task: t.ID, Item: linkedItem(w)}, strings.TrimPrefix(e.Key, receiptKey))
	}))
}

// ended marks an event as settled once KARMAX has it, or refused it for good.
func (f *Fleet) ended(t ledger.Task, e ledger.WorkEvent, now time.Time, err error) {
	refused := ""
	if err != nil {
		if !settled(err) {
			return
		}
		refused = err.Error()
		f.Log("work: %s: %s: %v", t.ID, e.Key, err)
	}
	f.logWork(t.ID, f.db.EndWorkEvent(e.ID, refused, now))
}

// sendNotes puts a task's events on its item, each on its own, but none
// before its start. One that was tried before may have arrived with its
// answer lost: it is looked for among the item's notes, as v has them.
func (f *Fleet) sendNotes(ctx context.Context, t ledger.Task, w ledger.TaskWork, v outbound.WorkView, evs []ledger.WorkEvent, now time.Time) {
	for _, e := range evs {
		id := "fleet:" + t.ID + ":" + e.Key
		if e.Tries > 0 && slices.ContainsFunc(v.Notes, func(n outbound.WorkNote) bool { return n.Event == id }) {
			f.ended(t, e, now, nil)
			continue
		}
		err := f.tryWork(ctx, t.ID, e.Key, now, func(ctx context.Context) error {
			if err := f.db.TryWorkEvent(e.ID); err != nil {
				return err // untried on record, a second try could write it twice
			}
			return f.work.rec.Note(ctx, w.Item, t.ID, id, e.Text)
		})
		f.ended(t, e, now, err)
		if e.Key == startKey && err != nil && !settled(err) {
			return
		}
	}
}

func linkedItem(w ledger.TaskWork) string {
	if w.Link != ledger.LinkOK {
		return ""
	}
	return w.Item
}

// WorkNote puts an agent's progress on its task's work item. It is queued on
// the ledger and sent by the pass, so it survives KARMAX being away. id is the
// caller's own for this note: one that is sent again after a lost answer is
// still one note, and the same words said again are another.
func (f *Fleet) WorkNote(_ context.Context, agent, task, id, text string, now time.Time) error {
	text = strings.TrimSpace(f.redactSecrets(text))
	if text == "" {
		return fmt.Errorf("%w: a note needs text", ErrBadInput)
	}
	if n := len([]rune(text)); n > maxWorkNote {
		return fmt.Errorf("%w: a note is at most %d characters; this one has %d", ErrBadInput, maxWorkNote, n)
	}
	if f.work.rec == nil {
		return fmt.Errorf("%w: work items are off", ErrConflict)
	}
	if task == "" {
		task = f.State(agent).Task
	}
	if task == "" {
		return fmt.Errorf("%w: %s has no task", ErrConflict, agent)
	}
	t, err := f.openTask(task)
	if err != nil {
		return err
	}
	switch {
	case agent != "" && t.Agent != agent:
		return fmt.Errorf("%w: task %s is not %s's", ErrForbidden, task, agent)
	case !t.AdminWork:
		return fmt.Errorf("%w: task %s is not the operator's own", ErrForbidden, task)
	case t.Work == nil || t.Work.Item == "" || t.Work.Link == ledger.LinkRefused:
		return fmt.Errorf("%w: task %s is on no work item: put progress in your report", ErrConflict, task)
	case t.Work.Own == ledger.OwnOther:
		return fmt.Errorf("%w: work item %s is not task %s's: leave it to its owner, and put progress in your report", ErrConflict, t.Work.Item, task)
	}
	if id == "" {
		id = fmt.Sprintf("%d %s", time.Now().UnixNano(), text)
	}
	if err := f.db.AddWorkEvent(task, noteKey+keyOf(id), text, now); err != nil {
		return err
	}
	f.startWork(now)
	return nil
}

// PackCount counts the operator's tasks that got a pack.
func (f *Fleet) PackCount(since time.Time) (ledger.PackCount, error) { return f.db.PackCount(since) }
