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
	// workAsked bounds one question of the pass, and workRest is how long it
	// leaves KARMAX alone after one that was not answered.
	workAsked = 5 * time.Second
	workRest  = time.Minute
	// workKept is how long after a task closed its events are still sent.
	workKept = 14 * 24 * time.Hour
	// noteKey starts the key of an agent's own note.
	noteKey     = "note-"
	receiptKey  = "receipt-"
	maxWorkNote = 1500
)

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
	if since := now.Sub(f.work.failed); since >= 0 && since < workRest {
		return
	}
	ts, err := f.db.WorkTasks(now.Add(-workKept))
	if err != nil {
		f.Log("work: ledger: %v", err)
		return
	}
	fails := 0
	for _, t := range ts {
		if ctx.Err() != nil || fails == 3 { // one bad item does not hold up the rest; a KARMAX that is away does
			return
		}
		if err := f.workTask(ctx, t, now); err != nil {
			f.work.failed = now
			fails++
			if !errors.Is(err, outbound.ErrWorkOff) && !errors.Is(err, outbound.ErrWorkMissing) {
				f.Log("work: %s: %v", t.ID, err)
			}
		}
	}
}

// workTask is the pass for one task. An error is KARMAX not answering.
func (f *Fleet) workTask(ctx context.Context, t ledger.Task, now time.Time) error {
	if t.Work == nil || !t.AdminWork {
		return nil
	}
	briefed, err := f.db.Briefed(t.ID)
	if err != nil {
		f.logWork(t.ID, err)
		return nil
	}
	if !briefed { // nothing began: no trace on the item but the claim, given up
		if !t.Closed.IsZero() && t.Work.Own == ledger.OwnYes {
			return f.giveUp(ctx, t)
		}
		return nil
	}
	w, onItem := *t.Work, t.Work.Item != "" && t.Work.Link != ledger.LinkRefused
	if onItem && w.Link == ledger.LinkUnchecked {
		actx, cancel := context.WithTimeout(ctx, workAsked)
		l := f.link(actx, f.workAsk(actx, t.ID, w.Item, t.Repo), t.Closed.IsZero())
		cancel()
		if l.state == ledger.LinkUnchecked {
			return errors.New(l.line)
		}
		if w, err = f.db.TaskWork(t.ID); err != nil {
			f.logWork(t.ID, err)
			return nil
		}
		onItem = l.state == ledger.LinkOK
		if t.Closed.IsZero() && (!onItem || w.Own == ledger.OwnOther) {
			f.tellAgent(ctx, t, l.line, now) // its brief could not say so
		}
	}
	f.queueEvents(t, w, onItem, now)
	if err := f.sendEvents(ctx, t, w, now); err != nil {
		return err
	}
	if !onItem {
		return nil
	}
	if t.Closed.IsZero() {
		return f.watchItem(ctx, t, w, now) // work_watch.go
	}
	if w.Own == ledger.OwnYes || w.Own == ledger.OwnUnknown {
		return f.giveUp(ctx, t)
	}
	return nil
}

// giveUp ends a closed task's claim. The item stays open, with nobody.
func (f *Fleet) giveUp(ctx context.Context, t ledger.Task) error {
	ctx, cancel := context.WithTimeout(ctx, workAsked)
	defer cancel()
	if err := f.work.rec.Release(ctx, t.Work.Item, t.ID); err != nil && !settled(err) {
		return err
	}
	f.logWork(t.ID, f.db.SetTaskOwn(t.ID, ledger.OwnReleased))
	return nil
}

// settled says asking again would change nothing.
func settled(err error) bool {
	return errors.Is(err, outbound.ErrWorkRefused) || errors.Is(err, outbound.ErrWorkNoItem)
}

// queueEvents files what the ledger says happened to a task. Each has a key,
// and a key is filed once.
func (f *Fleet) queueEvents(t ledger.Task, w ledger.TaskWork, onItem bool, now time.Time) {
	add := func(key, text string) { f.logWork(t.ID, f.db.AddWorkEvent(t.ID, key, text, now)) }
	if w.PackHash != "" {
		add(receiptKey+w.PackHash, "")
	}
	if !onItem {
		return
	}
	add("start", fmt.Sprintf("Fleet task %s started on %s.", t.ID, t.Agent))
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

// sendEvents sends a task's queued events in order. One that was tried before
// may have arrived with its answer lost, so it is looked for first.
func (f *Fleet) sendEvents(ctx context.Context, t ledger.Task, w ledger.TaskWork, now time.Time) error {
	evs, err := f.db.UnsentWorkEvents(t.ID)
	if err != nil {
		f.logWork(t.ID, err)
		return nil
	}
	for _, e := range evs {
		if err := f.sendEvent(ctx, t, w, e); err != nil && !settled(err) {
			return err
		} else {
			refused := ""
			if err != nil {
				refused = err.Error()
				f.Log("work: %s: %s: %v", t.ID, e.Key, err)
			}
			f.logWork(t.ID, f.db.EndWorkEvent(e.ID, refused, now))
		}
	}
	return nil
}

func (f *Fleet) sendEvent(ctx context.Context, t ledger.Task, w ledger.TaskWork, e ledger.WorkEvent) error {
	ctx, cancel := context.WithTimeout(ctx, workAsked)
	defer cancel()
	if hash, ok := strings.CutPrefix(e.Key, receiptKey); ok {
		return f.work.rec.Confirm(ctx, outbound.WorkAsk{Task: t.ID, Item: linkedItem(w)}, hash)
	}
	id := "fleet:" + t.ID + ":" + e.Key
	if e.Tries > 0 {
		v, err := f.work.rec.Item(ctx, w.Item)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(v.Notes, func(n outbound.WorkNote) bool { return n.Event == id }) {
			return nil
		}
	}
	if err := f.db.TryWorkEvent(e.ID); err != nil {
		return err // untried on record, a second try could write it twice
	}
	return f.work.rec.Note(ctx, w.Item, t.ID, id, e.Text)
}

func linkedItem(w ledger.TaskWork) string {
	if w.Link != ledger.LinkOK {
		return ""
	}
	return w.Item
}

// WorkNote puts an agent's progress on its task's work item. It is queued on
// the ledger and sent by the pass, so it survives KARMAX being away. The same
// text twice is one note.
func (f *Fleet) WorkNote(_ context.Context, agent, task, text string, now time.Time) error {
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
	if err := f.db.AddWorkEvent(task, noteKey+keyOf(text), text, now); err != nil {
		return err
	}
	f.startWork(now)
	return nil
}

// PackCount counts the operator's tasks that got a pack.
func (f *Fleet) PackCount(since time.Time) (ledger.PackCount, error) { return f.db.PackCount(since) }
