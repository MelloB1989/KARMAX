package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// reopenReported opens a task fleetd closed by itself again, in the session
// that worked on it, on a slot of the same agent. Any other task it leaves be.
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
		return err
	}
	archiveID, err := f.db.TaskArchive(task)
	if err != nil {
		return err
	}
	if archiveID == "" {
		return f.cannotReopen(t, "its session was not kept")
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	worker, skills, err := f.reserveReopened(t, now)
	if err != nil {
		return err
	}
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
		if err := f.db.RestoreTask(*t); err != nil {
			f.Log("ledger: close %s again: %v", task, err)
		}
		return fmt.Errorf("%w; the task stays closed, with its reports and its branch", why)
	}
	if err := f.giveSkills(dctx, worker, task, skills); err != nil {
		return back(fmt.Errorf("task %s was not opened again on %s: %w", task, worker, err))
	}
	if _, err := f.syncOut(dctx, worker, t.Repo); err != nil { // links.go: its host's mirror is current before it carries on
		return back(fmt.Errorf("task %s was not opened again on %s: %w", task, worker, err))
	}
	if err := f.restore(dctx, archiveID, worker, task, now); err != nil {
		return back(fmt.Errorf("task %s: its session could not be resumed on %s: %w", task, worker, err))
	}
	f.planTaskReopened(task, true, now)
	f.event(worker, "fleet.reopen", "", map[string]string{"task": task, "archive": archiveID})
	return nil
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
// own first, as the task was given.
func (f *Fleet) reserveReopened(t *ledger.Task, now time.Time) (string, []taskSkill, error) {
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
	if err := f.assign(worker, t.ID, t.Assigner, now); err != nil {
		return "", nil, err
	}
	open := *t
	open.Agent, open.Closed, open.Outcome, open.AutoClosed = worker, time.Time{}, "", false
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
