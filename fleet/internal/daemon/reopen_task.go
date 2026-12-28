package daemon

import (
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
// The reopening is on the ledger from before the task is changed until its
// session is back: a fleetd that stops in between leaves it to the next one
// (settleReopenings). Meanwhile nothing is sent to the worker, whose session
// is about to be replaced (reopeningOn): messages are held for the old one.
func (f *Fleet) reopenReported(ctx context.Context, task string, now time.Time) error {
	t, err := f.db.Task(task)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // openTask says so
	}
	if err != nil || t.Closed.IsZero() || !t.AutoClosed {
		return err
	}
	if project, ok := f.db.TaskProject(task); ok && project != "" {
		if err := f.ProjectWritable(project); err != nil {
			return err
		}
	}
	if done, err := f.reopenInPlace(t); err != nil || done {
		f.planTaskReopened(task, err == nil, now)
		if err == nil {
			f.sayEndedGrants(ctx, task)
		}
		return err
	}
	archiveID, err := f.db.TaskArchive(task)
	if err != nil {
		return err
	}
	if archiveID == "" {
		return f.cannotReopen(t, "its session was not kept")
	}
	m, err := archive.Load(f.archiveRoot(), archiveID)
	if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	worker, skills, err := f.reserveReopened(t, m.SessionID, now)
	defer f.setReopening(worker, "")
	back := func(why error) error {
		f.runMu.Lock()
		defer f.runMu.Unlock()
		f.locks[worker].Lock()
		defer f.locks[worker].Unlock()
		if st := f.State(worker); st.Task == task {
			st.Task = ""
			if st.Phase == reconcile.Waiting {
				st.Phase = reconcile.Standby
			}
			f.setState(st)
		}
		if err := f.db.EndReopening(task, true); err != nil {
			f.Log("ledger: close %s again: %v", task, err)
		}
		return fmt.Errorf("%w; the task stays closed, with its reports and its branch", why)
	}
	if err != nil {
		if worker != "" {
			return back(err)
		}
		return err
	}
	// A message on its way to the worker's present session ends first, and
	// that session is not replaced under it.
	mu := f.sendLock(worker)
	mu.Lock()
	looked := f.State(worker).RecordedAt // the last look: what came before it, the session has dealt with
	wrote, err := f.db.WrittenTo(worker, looked.Add(-f.holdAfter))
	mu.Unlock()
	if err != nil {
		return back(err)
	} else if wrote {
		return back(fmt.Errorf("%w: task %s was not opened again: %s was sent a message just now; send this follow-up again in a few minutes", ErrConflict, task, worker))
	}
	if err := f.giveSkills(dctx, worker, task, skills); err != nil {
		return back(fmt.Errorf("task %s was not opened again on %s: %w", task, worker, err))
	}
	if _, err := f.syncOut(dctx, worker, t.Repo); err != nil { // links.go: its host's mirror is current before it carries on
		return back(fmt.Errorf("task %s was not opened again on %s: %w", task, worker, err))
	}
	// A fleetd that stopped as it resumed the session can have left it running.
	if f.State(worker).SessionID != m.SessionID {
		if err := f.restore(dctx, archiveID, worker, task, now); err != nil {
			return back(fmt.Errorf("task %s: its session could not be resumed on %s: %w", task, worker, err))
		}
	}
	if cur, err := f.db.Task(task); err != nil {
		return back(err)
	} else if !cur.Closed.IsZero() {
		return back(fmt.Errorf("%w: task %s was closed as %s while it was being opened again", ErrConflict, task, cur.Outcome))
	}
	if err := f.db.EndReopening(task, false); err != nil {
		return back(err)
	}
	f.planTaskReopened(task, true, now)
	f.event(worker, "fleet.reopen", "", map[string]string{"task": task, "archive": archiveID})
	f.sayEndedGrants(ctx, task)
	return nil
}

// settleReopenings ends the reopenings the last fleetd left halfway: one whose
// session is back is finished, any other undone, so that no task is open in a
// session that knows nothing of it. New calls it before anything is sent.
func (f *Fleet) settleReopenings(now time.Time) error {
	rs, err := f.db.Reopenings()
	if err != nil {
		return err
	}
	for _, r := range rs {
		st, known := f.states[r.Worker]
		on := known && st.Task == r.Task
		if on && st.SessionID == r.Session {
			if err := f.db.EndReopening(r.Task, false); err != nil {
				return err
			}
			f.planTaskReopened(r.Task, true, now)
			f.event(r.Worker, "fleet.reopen", st.SessionID, map[string]string{"task": r.Task})
			f.sayUnsent(r.Task, "is open again", now)
			continue
		}
		if on {
			st.Task, st.Done = "", false
			if st.Phase == reconcile.Waiting {
				st.Phase = reconcile.Standby
			}
			f.setState(st)
		}
		if err := f.db.EndReopening(r.Task, true); err != nil {
			return err
		}
		f.event(r.Worker, "fleet.reopen_undone", "", map[string]string{"task": r.Task})
		f.sayUnsent(r.Task, "is closed as before", now)
	}
	return nil
}

// sayUnsent files a line in a task's thread: the follow-up that was opening it
// again when fleetd stopped was not sent, and how the task is now.
func (f *Fleet) sayUnsent(task, how string, now time.Time) {
	t, err := f.db.Task(task)
	if err == nil {
		err = f.db.AddRelay(ledger.Relay{From: fleetdAgent, To: t.Assigner, Task: task, Kind: ledger.KindProgress, At: now, Delivered: true,
			Text: fmt.Sprintf("fleetd stopped while a follow-up was opening this task again. The task %s, and the follow-up did not reach the agent: send it again with fleetctl followup %s \"<text>\".", how, task)})
	}
	f.logErr("reopening of "+task, err)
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
// which secrets the task has no more.
func (f *Fleet) sayEndedGrants(ctx context.Context, task string) {
	r := FollowReplyOf(ctx)
	if r == nil {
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

// reopenInPlace opens a task again whose session has not been archived yet:
// the agent only goes on.
func (f *Fleet) reopenInPlace(t *ledger.Task) (bool, error) {
	if err := f.known(t.Agent); err != nil {
		return false, nil
	}
	f.locks[t.Agent].Lock()
	defer f.locks[t.Agent].Unlock()
	st := f.State(t.Agent)
	if st.Task != t.ID || !st.Done {
		return false, nil
	}
	if ok, err := f.db.ReopenReported(t.ID, t.Agent); err != nil || !ok {
		return ok, err
	}
	st.Done, st.DoneAt = false, time.Time{}
	if st.Phase == reconcile.Standby {
		st.Phase = reconcile.Waiting
	}
	f.setState(st)
	f.event(t.Agent, "fleet.reopen", st.SessionID, map[string]string{"task": t.ID})
	return true, nil
}

// reserveReopened gives a closed task back to a free slot of its agent, its
// own first, as the task was given. With a worker and an error, the reopening
// was begun and is to be undone.
func (f *Fleet) reserveReopened(t *ledger.Task, session string, now time.Time) (string, []taskSkill, error) {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if cur, err := f.db.Task(t.ID); err != nil {
		return "", nil, err
	} else if cur.Closed.IsZero() || !cur.AutoClosed {
		return "", nil, fmt.Errorf("%w: task %s is being opened again by another follow-up; send this one again in a minute", ErrConflict, t.ID)
	}
	names, err := f.db.TaskSkills(t.ID)
	if err != nil {
		return "", nil, err
	}
	for i, e := range names {
		names[i] = parseEntry(e).name
	}
	project, _ := f.db.TaskProject(t.ID)
	var skills []taskSkill
	if len(names) > 0 {
		admin := f.OperatorAssigner(t.Assigner)
		if skills, err = f.taskSkills(project, t.Assigner, names, admin, admin); err != nil {
			return "", nil, f.cannotReopen(t, "its skills: "+err.Error())
		}
	}
	base, worker, why := identity.Base(t.Agent), "", "it is not in this fleet any more"
	for _, c := range f.pickWith(t.Repo, t.Assigner, "", []string{base}, skills, now).Candidates {
		switch {
		case identity.Base(c.Agent) != base:
		case c.Eligible && (worker == "" || c.Agent == t.Agent):
			worker = c.Agent
		case c.Agent == t.Agent:
			why = c.Agent + " " + c.Why
		}
	}
	if worker == "" {
		return "", nil, f.cannotReopen(t, base+" has no free slot ("+why+")")
	}
	if err := f.db.BeginReopening(ledger.Reopening{Task: t.ID, Worker: worker, Session: session}, now); err != nil {
		return "", nil, err
	}
	f.setReopening(worker, t.ID)
	if err := f.assign(worker, t.ID, t.Assigner, now); err != nil {
		return worker, nil, err
	}
	open := *t
	open.Agent = worker
	open.AdminWork = t.AdminWork && !f.Sandbox(worker)
	return worker, skills, f.db.RestoreTask(open)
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
func (f *Fleet) planTaskReopened(task string, ok bool, now time.Time) {
	pt, err := f.db.PlanTaskOf(task)
	if !ok || err != nil || pt == nil || pt.Task != task || pt.State != ledger.PlanReview {
		return
	}
	f.casPlan(pt, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking)}, now)
}
