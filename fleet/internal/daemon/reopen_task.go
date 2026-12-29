package daemon

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// reopenReported opens a task fleetd closed by itself again, in the session
// that worked on it, on a slot of the same agent. Any other task it leaves be.
//
// The ledger's reopenings has a row of it from before the first change
// (openIn) until its follow-up is on the ledger or was refused (Followup): a
// fleetd that stops in between leaves it to the next one (settleTasks). Meanwhile
// nothing is sent to a worker whose session is about to be replaced
// (reopeningOn): messages are held for the old one.
//
// The note is what fleetd says of the task's repo in the follow-up, "" when nothing was opened.
func (f *Fleet) reopenReported(ctx context.Context, task, from string, now time.Time) (string, error) {
	t, err := f.db.Task(task)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil // openTask says so
	}
	if err != nil || t.Closed.IsZero() || !t.AutoClosed {
		return "", err
	}
	project, _ := f.db.TaskProject(task)
	if project != "" {
		if err := f.ProjectWritable(project); err != nil {
			return "", err
		}
	}
	if !f.Sandbox(t.Agent) { // fresh.go: before anything is opened, as a source may not answer
		branch, err := f.db.TaskStart(task)
		if err != nil {
			return "", err
		}
		if _, _, err := f.freshStart(ctx, t.Repo, project, branch); err != nil && !errors.Is(err, errNoBranch) {
			return "", err
		}
	}
	worker := t.Agent
	if in, err := f.openIn(t, worker, "", now); err != nil { // its session is still there
		return "", err
	} else if !in {
		if worker, err = f.bringBack(ctx, t, now); err != nil {
			return "", err
		}
	}
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	note, err := f.handout(hctx, worker, t.Repo, project, task, from, false, now)
	if err != nil { // it is open, and its follow-up goes out all the same
		note = "fleetd could not bring this host's copy of the repo up to date: " + oneLine(clip(err.Error(), 200))
	}
	f.planTaskReopened(task, now)
	f.event(worker, "fleet.reopen", f.State(worker).SessionID, map[string]string{"task": task})
	f.sayEndedGrants(ctx, task)
	return note, nil
}

// bringBack opens a task again whose session was archived, on a free slot of
// its agent, and says on which.
func (f *Fleet) bringBack(ctx context.Context, t *ledger.Task, now time.Time) (string, error) {
	archiveID, err := f.db.TaskArchive(t.ID)
	if err != nil {
		return "", err
	}
	if archiveID == "" {
		return "", f.cannotReopen(t, "its session was not kept")
	}
	m, err := archive.Load(f.archiveRoot(), archiveID)
	if err != nil {
		return "", err
	}
	defer f.releaseSlots(t.ID, "")
	worker, skills, err := f.reserveReopened(ctx, t, m.SessionID, now)
	if err != nil {
		return "", err
	}
	back := func(why error) (string, error) {
		f.logErr("close "+t.ID+" again", f.undoReopening(ledger.Reopening{Task: t.ID, Worker: worker, Session: m.SessionID}, now))
		return "", fmt.Errorf("%w; the task stays closed, with its reports and its branch", why)
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	if err := f.giveSkills(dctx, worker, t.ID, skills); err != nil {
		return back(fmt.Errorf("task %s was not opened again on %s: %w", t.ID, worker, err))
	}
	if _, err := f.syncOut(dctx, worker, t.Repo); err != nil { // links.go: its host's mirror is current before it carries on
		return back(fmt.Errorf("task %s was not opened again on %s: %w", t.ID, worker, err))
	}
	if f.State(worker).SessionID != m.SessionID { // else somebody restored it there
		if err := f.restore(dctx, archiveID, worker, t.ID, now); err != nil {
			return back(fmt.Errorf("task %s: its session could not be resumed on %s: %w", t.ID, worker, err))
		}
	}
	if cur, err := f.db.Task(t.ID); err != nil {
		return back(err)
	} else if !cur.Closed.IsZero() {
		return back(fmt.Errorf("%w: task %s was closed as %s while it was being opened again", ErrConflict, t.ID, cur.Outcome))
	}
	return worker, nil
}

// openIn writes a reopening down, then opens its task on worker: on the
// ledger, then in the worker's state. The session is the one to be resumed
// there; "" is the one the worker has, when it is the task's and not archived
// yet. False, and nothing changed, when the worker is not free for it.
func (f *Fleet) openIn(t *ledger.Task, worker, session string, now time.Time) (bool, error) {
	if err := f.known(worker); err != nil {
		return false, nil
	}
	f.locks[worker].Lock()
	defer f.locks[worker].Unlock()
	st := f.State(worker)
	if session == "" {
		if st.Task != t.ID || !st.Done {
			return false, nil
		}
		session = st.SessionID
	} else if st.Task != "" || st.Done {
		return false, nil
	}
	f.stand.mu.Lock()
	sender := f.stand.sender[t.ID]
	f.stand.mu.Unlock()
	if err := f.db.BeginReopening(ledger.Reopening{Task: t.ID, Worker: worker, Session: session, Sender: sender}, now); err != nil {
		return false, err
	}
	if ok, err := f.db.ReopenReported(t.ID, worker); err != nil || !ok {
		if err == nil {
			err = fmt.Errorf("%w: task %s was opened or closed by somebody else just now; send this follow-up again", ErrConflict, t.ID)
		}
		return false, errors.Join(err, f.db.EndReopening(t.ID, true))
	}
	if st.Task != t.ID {
		st.ModelHand, st.ModelHandSession, st.ModelHandWant = "", "", "" // picked for what came before
		st.NudgedAt, st.LastBusy = time.Time{}, now
	}
	st.Task, st.Done, st.DoneAt = t.ID, false, time.Time{}
	if st.Phase == reconcile.Standby {
		st.Phase = reconcile.Waiting
	}
	f.setState(st)
	f.heldChanged(worker) // held.go
	return true, nil
}

// undoReopening closes a task again whose reopening failed or was cut short,
// and files lines with that. Its slot may run the task's session or the one
// before, whatever its state says, so it is done with both: it gets a fresh
// one before it is free. Doing it twice changes nothing.
func (f *Fleet) undoReopening(r ledger.Reopening, now time.Time, lines ...ledger.Relay) error {
	if mu := f.locks[r.Worker]; mu != nil { // else it left the fleet
		mu.Lock()
		defer mu.Unlock()
		if st := f.State(r.Worker); st.Task == r.Task || st.Task == "" {
			st.Task = ""
			if st.SessionID == r.Session {
				st.Task = r.Task // what it is archived as
			}
			f.setState(asDone(st, now))
		}
	}
	return f.db.EndReopening(r.Task, true, lines...)
}

// asDone is a worker's state once its task is over: it rotates when idle.
func asDone(st reconcile.State, now time.Time) reconcile.State {
	st.Done, st.DoneAt = true, now
	if st.Phase == reconcile.Waiting {
		st.Phase = reconcile.Standby
	}
	return st
}

// settleTasks puts right what the last fleetd left halfway, before anything is sent
// and any slot counts as free. New calls it; it may stop anywhere and run
// again. A reopening whose session is back is finished, any other undone, and
// the sender of its follow-up is told that it was lost; one whose task went on
// since is only forgotten. Then each worker's state is made to agree with the
// ledger on whether its task is open.
func (f *Fleet) settleTasks(now time.Time) error {
	rs, err := f.db.Reopenings()
	if err != nil {
		return err
	}
	for _, r := range rs {
		st := f.State(r.Worker)
		back := st.Task == r.Task && st.SessionID == r.Session
		if on, err := f.db.WentOn(r, back); err != nil {
			return err
		} else if on {
			if err := f.db.EndReopening(r.Task, false); err != nil {
				return err
			}
			continue
		}
		t, err := f.db.Task(r.Task)
		if err != nil {
			return err
		}
		if back && (t.Closed.IsZero() || t.AutoClosed) {
			if _, err := f.db.ReopenReported(r.Task, r.Worker); err != nil {
				return err
			}
			st.Done, st.DoneAt = false, time.Time{}
			f.setState(st)
			f.planTaskReopened(r.Task, now)
			err = f.db.EndReopening(r.Task, false, f.unsent(r, t, "is open again", now))
		} else {
			err = f.undoReopening(r, now, f.unsent(r, t, "is closed", now))
		}
		if err != nil {
			return err
		}
		f.event(r.Worker, "fleet.reopen_settled", "", map[string]any{"task": r.Task, "open": back})
	}
	for _, name := range f.cfg.WorkerNames() {
		st := f.State(name)
		if st.Task == "" {
			continue
		}
		t, err := f.db.Task(st.Task)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return err
		}
		switch {
		case !t.Closed.IsZero():
			if !st.Done {
				f.setState(asDone(st, now))
			}
			if t.AutoClosed {
				f.planTaskClosed(t.ID, "done", now)
			}
		case st.Done && t.Agent == name:
			if pt, err := f.db.PlanTaskOf(t.ID); err != nil {
				return err
			} else if pt != nil && pt.Task == t.ID && pt.State == ledger.PlanParked {
				if err := f.db.CloseTask(t.ID, now, "parked", "", ""); err != nil {
					return err
				}
				continue
			}
			// How it ended was not written down. Its session is still there, so
			// it goes on: reported done, it closes by itself.
			st.Done, st.DoneAt = false, time.Time{}
			if st.Phase == reconcile.Standby {
				st.Phase = reconcile.Waiting
			}
			f.setState(st)
		}
	}
	return nil
}

// unsent is the line to whoever sent the follow-up that was opening a task
// again when fleetd stopped: it was not sent, and how the task is now. It is
// in their inbox, or held for their session until the first look.
func (f *Fleet) unsent(r ledger.Reopening, t *ledger.Task, how string, now time.Time) ledger.Relay {
	line := ledger.Relay{From: fleetdAgent, To: cmp.Or(r.Sender, t.Assigner), Task: r.Task, Kind: ledger.KindProgress, At: now, Delivered: true,
		Text: string(f.seal(own(fmt.Sprintf("fleetd stopped while a follow-up was opening task %s again. The task %s, and the follow-up did not reach the agent: send it again with fleetctl followup %s \"<text>\".", r.Task, how, r.Task))))}
	if _, ok := f.cfg.Worker(line.To); ok || line.To == f.cfg.Orchestrator.Name {
		line.Delivered, line.Error = false, ledger.Held
	} else if p, err := f.leadProject(line.To); err == nil && p != "" {
		f.stand.toLeads = append(f.stand.toLeads, line) // an inbox alone does not reach a lead
	}
	return line
}

// setReopening marks a worker whose session a reopening replaces; "" ends it.
func (f *Fleet) setReopening(worker, task string) {
	f.stand.mu.Lock()
	defer f.stand.mu.Unlock()
	if task == "" {
		delete(f.stand.reopening, worker)
		return
	}
	if f.stand.reopening == nil {
		f.stand.reopening = map[string]string{}
	}
	f.stand.reopening[worker] = task
}

// releaseSlots ends what setReopening marked for a task, but on worker.
func (f *Fleet) releaseSlots(task, worker string) {
	f.stand.mu.Lock()
	defer f.stand.mu.Unlock()
	for w, on := range f.stand.reopening {
		if on == task && w != worker {
			delete(f.stand.reopening, w)
		}
	}
}

// reopeningOn is the task being opened again on a worker, "" for none.
func (f *Fleet) reopeningOn(worker string) string {
	f.stand.mu.Lock()
	defer f.stand.mu.Unlock()
	return f.stand.reopening[worker]
}

// followTurn waits until the follow-ups to a task that came before this one
// are sent or refused, so that they arrive in order, and none passes a
// reopening. Call the function it returns once this one is.
func (f *Fleet) followTurn(ctx context.Context, task string) (func(), error) {
	me := make(chan struct{})
	f.stand.mu.Lock()
	if f.stand.turns == nil {
		f.stand.turns = map[string][]chan struct{}{}
	}
	q := append(f.stand.turns[task], me)
	f.stand.turns[task] = q
	f.stand.mu.Unlock()
	if len(q) == 1 {
		close(me)
	}
	leave := func() {
		f.stand.mu.Lock()
		defer f.stand.mu.Unlock()
		q := f.stand.turns[task]
		i := slices.Index(q, me)
		if q = slices.Delete(q, i, i+1); len(q) == 0 {
			delete(f.stand.turns, task)
			return
		}
		f.stand.turns[task] = q
		if i == 0 {
			close(q[0])
		}
	}
	select {
	case <-me:
		return leave, nil
	case <-ctx.Done():
		leave()
		return nil, fmt.Errorf("%w: an earlier follow-up to task %s is still on its way; this one was not sent, send it again in a minute", ErrConflict, task)
	}
}

// sentBy notes who sent the follow-up to a task whose turn it is; "" ends it.
func (f *Fleet) sentBy(task, from string) {
	f.stand.mu.Lock()
	defer f.stand.mu.Unlock()
	if from == "" {
		delete(f.stand.sender, task)
		return
	}
	if f.stand.sender == nil {
		f.stand.sender = map[string]string{}
	}
	f.stand.sender[task] = from
}

// FollowReply is what a follow-up's sender is told besides that it was sent.
type FollowReply struct{ Warning string }

type followReplyKey struct{}

// WithFollowReply makes Followup fill r in.
func WithFollowReply(ctx context.Context, r *FollowReply) context.Context {
	return context.WithValue(ctx, followReplyKey{}, r)
}

// FollowReplyOf is the one ctx carries, nil for none.
func FollowReplyOf(ctx context.Context) *FollowReply {
	r, _ := ctx.Value(followReplyKey{}).(*FollowReply)
	return r
}

// sayEndedGrants tells the sender of a follow-up that opened a task again
// which secrets the task has no more, if they may know (namesSecrets).
func (f *Fleet) sayEndedGrants(ctx context.Context, task string) {
	r := FollowReplyOf(ctx)
	if r == nil {
		return
	}
	f.stand.mu.Lock()
	sender := f.stand.sender[task]
	f.stand.mu.Unlock()
	if !f.namesSecrets(sender) {
		return
	}
	names, err := f.db.EndedGrants(task)
	if err != nil {
		f.Log("ledger: ended grants of %s: %v", task, err)
	}
	if names != "" {
		r.Warning = fmt.Sprintf("task %s is open again without the secret grants that ended when it closed: %s. Grant them again if it still needs them.", task, names)
	}
}

// namesSecrets says a name may read which secrets a task was granted: the
// operator's side, but no lead and no guest (addGrant).
func (f *Fleet) namesSecrets(who string) bool {
	p, err := f.leadProject(who)
	return err == nil && p == "" && f.OperatorAssigner(who)
}

// reserveReopened opens a closed task on a free slot of its agent, its own
// first. A slot whose session was sent something a moment ago is not taken
// from under it: with no other free, messages to it are held until a look has
// seen that session quiet, quietWait at most, and no longer than the sender
// waits: who is gone may send it again. bringBack releases the slots.
func (f *Fleet) reserveReopened(ctx context.Context, t *ledger.Task, session string, now time.Time) (string, []taskSkill, error) {
	names, err := f.db.TaskSkills(t.ID)
	if err != nil {
		return "", nil, err
	}
	for i, e := range names {
		s := parseEntry(e)
		if names[i] = s.name; s.source == "library" {
			names[i] = fromLibrary + s.name
		}
	}
	project, _ := f.db.TaskProject(t.ID)
	var skills []taskSkill
	if len(names) > 0 {
		admin := f.OperatorAssigner(t.Assigner)
		if skills, err = f.taskSkills(project, t.Assigner, names, admin, admin); err != nil {
			return "", nil, f.cannotReopen(t, "its skills: "+err.Error())
		}
	}
	began, waited := time.Now(), false
	for {
		if err := ctx.Err(); err != nil {
			return "", nil, fmt.Errorf("task %s was not opened again, and this follow-up was not sent: its sender did not wait: %w", t.ID, err)
		}
		worker, busy, err := f.reserveSlot(t, session, skills, now.Add(time.Since(began)))
		if worker != "" {
			f.releaseSlots(t.ID, worker)
			return worker, skills, nil
		}
		waited = waited || busy
		if !waited || time.Since(began) >= f.quietWait {
			return "", nil, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(f.waitEvery):
		}
	}
}

// reserveSlot opens a task on the first slot of its agent that is free and
// quiet. Busy says that one is free but was just written to: it is marked
// (setReopening), so that nothing more is sent to it.
func (f *Fleet) reserveSlot(t *ledger.Task, session string, skills []taskSkill, now time.Time) (worker string, busy bool, err error) {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	base, why := identity.Base(t.Agent), "it is not in this fleet any more"
	var free []string
	for _, c := range f.pickWith(t.Repo, t.Assigner, "", []string{base}, skills, now).Candidates {
		switch {
		case identity.Base(c.Agent) != base:
		case c.Eligible && c.Agent == t.Agent:
			free = slices.Insert(free, 0, c.Agent)
		case c.Eligible:
			free = append(free, c.Agent)
		case c.Agent == t.Agent:
			why = c.Agent + " " + c.Why
		}
	}
	for _, w := range free {
		if on := f.reopeningOn(w); on != "" && on != t.ID {
			busy = true // kept quiet for another task
			continue
		}
		f.setReopening(w, t.ID)
		if quiet, err := f.quiet(w); err != nil {
			return "", false, err
		} else if !quiet {
			busy = true
			continue
		}
		if ok, err := f.openIn(t, w, session, now); err != nil {
			return "", false, err
		} else if ok {
			return w, false, nil
		}
	}
	if busy {
		return "", true, fmt.Errorf("%w: task %s was not opened again: %s was sent a message just now; send this follow-up again in a few minutes", ErrConflict, t.ID, base)
	}
	return "", false, f.cannotReopen(t, base+" has no free slot ("+why+")")
}

// quiet says that nothing is on its way to a worker, and that its last look
// was long enough after the last message to have seen what came of it.
func (f *Fleet) quiet(worker string) (bool, error) {
	mu := f.sendLock(worker)
	if !mu.TryLock() {
		return false, nil
	}
	defer mu.Unlock()
	wrote, err := f.db.WrittenTo(worker, f.State(worker).RecordedAt.Add(-f.holdAfter))
	return !wrote, err
}

// cannotReopen says why a follow-up cannot go to a task closed by itself, and
// what to do instead.
func (f *Fleet) cannotReopen(t *ledger.Task, why string) error {
	branch := ""
	if t.Branch != "" {
		branch = " and its branch " + t.Branch
	}
	return fmt.Errorf("%w: task %s was closed by itself after its report, and cannot go on now: %s. Send the follow-up again when %s has a free slot, or give a new task with fleetctl run that names the old one's report (fleetctl result %s)%s",
		ErrConflict, t.ID, why, identity.Base(t.Agent), t.ID, branch)
}

// planTaskReopened puts the plan task of a task that is open again back to
// work, unless it was reviewed, merged or given to another since.
func (f *Fleet) planTaskReopened(task string, now time.Time) {
	pt, err := f.db.PlanTaskOf(task)
	if err != nil || pt == nil || pt.Task != task || pt.State != ledger.PlanReview {
		return
	}
	f.casPlan(pt, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking)}, now)
}
