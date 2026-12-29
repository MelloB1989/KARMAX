package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// TakePlanTask says that a ready plan task's work is another task of the project: the plan task takes that one as its
// own, with its branch and report, as if fleetd had handed it out. An open task makes it working, a reported or done one
// is in review, a queued or merged one is that. It starts nothing and tells no agent.
func (f *Fleet) TakePlanTask(ctx context.Context, project, id string, in fleetapi.PlanTaskBy, now time.Time) (*fleetapi.PlanTask, error) {
	if id == "" || in.By == "" {
		return nil, fmt.Errorf("%w: name the plan task and the task that does its work", ErrBadInput)
	}
	p, err := f.db.Project(project)
	if err != nil {
		return nil, notFoundProject(err)
	}
	mu := f.projLock(project)
	mu.Lock()
	defer mu.Unlock()
	if err := f.ProjectWritable(project); err != nil {
		return nil, err
	}
	pt, err := f.planTask(project, id)
	if err != nil {
		return nil, fmt.Errorf("%w: no plan task %s in project %s", ErrNoTask, id, project)
	}
	ft, err := f.db.Task(in.By)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if filed, ferr := f.db.TaskFiled(in.By); ferr != nil {
		return nil, ferr
	} else if err != nil || filed != project {
		return nil, fmt.Errorf("%w %s in project %s", ErrNoTask, in.By, project) // as one that is not there
	}
	reply := func(t *ledger.PlanTask) *fleetapi.PlanTask {
		return &fleetapi.PlanTask{ID: t.ID, Milestone: t.Milestone, Title: t.Title, State: t.State, Repo: firstNonEmpty(t.Repo, p.Repo), Task: t.Task, Agent: ft.Agent}
	}
	if pt.Task == ft.ID && pt.State != ledger.PlanReady {
		return reply(pt), nil // it has it already
	}
	if f.guest(ft.Assigner) || f.Sandbox(ft.Agent) || ft.Assigner == fleetdAgent {
		return nil, fmt.Errorf("%w: task %s is not the project's own work (a guest's, or a review of fleetd's)", ErrForbidden, ft.ID)
	}
	if pt.State != ledger.PlanReady {
		return nil, fmt.Errorf("%w: plan task %s is %s; only a ready one takes another task's work", ErrConflict, id, pt.State)
	}
	if pt.Task != "" { // its last run did not get through, as far as fleetd knows
		if run, err := f.db.Task(pt.Task); err == nil && f.briefLanded(run) {
			return nil, fmt.Errorf("%w: task %s, the last run of plan task %s, reached its agent after all; look again in a minute", ErrConflict, pt.Task, id)
		}
	}
	other, err := f.db.PlanTaskOf(ft.ID)
	if err != nil {
		return nil, err
	}
	item, err := f.db.TaskItem(ft.ID)
	if err != nil {
		return nil, err
	}
	if other != nil && other.ID != id {
		item = other.ID
	}
	if item != "" && item != id {
		return nil, fmt.Errorf("%w: task %s belongs to plan task %s", ErrConflict, ft.ID, item)
	}
	state, err := f.stateBy(p, ft)
	if err != nil {
		return nil, err
	}

	by := firstNonEmpty(in.From, ledger.Operator)
	ok, err := f.db.TakeTask(*pt, ft.ID, state, fmt.Sprintf("its work is task %s, said by %s at %s", ft.ID, by, now.UTC().Format("2 Jan 15:04 UTC")), now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: plan task %s moved; try again", ErrConflict, id)
	}
	pt.State, pt.Task = state, ft.ID
	f.event(by, "fleet.plan_taken", "", map[string]string{"project": project, "item": id, "task": ft.ID, "state": state})
	f.note(project, ledger.NoteStep, "taken:"+id, by, fmt.Sprintf("Plan task %s (%s) was done as task %s, not handed out itself.", id, pt.Title, ft.ID), now)
	if pt.Kind != "" && len(f.cfg.Skills.Library) > 0 {
		if kind, _, err := f.db.TaskKind(ft.ID); err != nil || kind == "" { // its merge is judged by the plan task's rules
			f.logErr("ledger: the kind of "+ft.ID, errors.Join(err, f.db.SetTaskKind(ft.ID, pt.Kind)))
		}
	}
	for _, key := range []string{undeliveredKey(id), unstartableKey(id)} {
		f.logErr("ledger: told "+project, f.db.ForgetTold(project, key, nil))
	}
	switch state {
	case ledger.PlanWorking:
		f.handHeld(project, id, ft.Agent, ft.ID) // threads.go
	case ledger.PlanMerged:
		_, err := f.db.ResolveLinks(project, id, now)
		f.logErr("ledger: links to "+project+"/"+id, err)
		f.milestoneDone(project, id, now)
	}
	if state != ledger.PlanWorking {
		f.logErr("ledger: links from "+project+"/"+id, f.db.ResolveLinksFrom(project, id, ledger.LinkBlockedOn, now))
	}
	return reply(pt), nil
}

// stateBy is the state of a plan task whose work ft is.
func (f *Fleet) stateBy(p *ledger.Project, ft *ledger.Task) (string, error) {
	ms, err := f.db.Merges(p.ID, false)
	if err != nil {
		return "", err
	}
	has := func(states ...string) bool {
		return slices.ContainsFunc(ms, func(m ledger.Merge) bool { return m.Task == ft.ID && slices.Contains(states, m.State) })
	}
	switch {
	case has(ledger.MergeMerged):
		return ledger.PlanMerged, nil
	case has(ledger.MergeWaiting, ledger.MergeReady, ledger.MergeRunning):
		return ledger.PlanQueued, nil
	case !ft.Closed.IsZero():
		if !StepDone(ft.Outcome) {
			return "", fmt.Errorf("%w: task %s ended without its work done (%s)", ErrConflict, ft.ID, firstNonEmpty(ft.Outcome, "no outcome"))
		}
		return ledger.PlanReview, nil
	}
	s, err := f.db.Standing(ft.ID, ft.Agent)
	if err != nil {
		return "", err
	}
	if s.Last != nil && s.Last.Kind == ledger.KindReport && !slices.ContainsFunc(s.After, func(r ledger.Relay) bool { return f.instructs(ft, r) }) {
		if _, done := readReport(s.Last.Text); done {
			return ledger.PlanReview, nil
		}
	}
	return ledger.PlanWorking, nil
}
