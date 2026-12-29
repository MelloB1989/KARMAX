package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/plan"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// projState is the projects core's state: the lead desk, when each plan was last read, and each project's lock.
type projState struct {
	mu         sync.Mutex
	desk       LeadDesk
	asksOfLead func(ctx context.Context, project string) (asks, notYet bool) // see SetAsksOfLead
	leads      map[string]string                                             // a lead token's hash to its project (lead.go)
	importAt   map[string]time.Time
	importErr  map[string]string
	loopAt     time.Time
	locks      map[string]*sync.Mutex
	pass       sync.Mutex                                                                 // held by a plans pass; a tick that finds it held skips
	tokens     sync.Mutex                                                                 // a lead token is minted or revoked under it, so none is minted for a closed project
	turnsMu    sync.Mutex                                                                 // guards turnsRead, and is held while turns are filed
	turnsRead  map[string]int64                                                           // how far each lead's turns are filed (projecttime.go)
	skillsMu   sync.Mutex                                                                 // guards skillsRead, and is held while a lead's skills are filed
	skillsRead map[string]int64                                                           // how far each lead's transcript is read for them (skillsused.go)
	extraSpans func(ctx context.Context, project string) ([]fleetapi.ExtraSpan, []string) // projecttime.go
	handing    map[int64]int                                                              // messages a lead's wait is being given (leadwake.go)
	waking     map[string]bool                                                            // projects whose lead is being told right now (leadwake.go)
	wakeAgain  map[string]time.Time                                                       // when a lead that could not be told is tried again
	idleSince  map[string]time.Time                                                       // since when fleetd sees a lead idle (leadidle.go)
	closeSeen  map[string]bool                                                            // projects this fleetd's close check has looked at (close.go)
	closeAsked map[string]bool                                                            // project@question the operator was told holds a done project open
	wg         sync.WaitGroup
}

var projectID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`) // and at most fleetapi.MaxProjectID

// Retries and deadlines of plan tasks.
const (
	maxTries        = 3                // runs that end without a report before fleetd stops dispatching a plan task
	lostDispatch    = 10 * time.Minute // how long a plan task may name a fleet task the ledger never recorded, or one its agent left
	maxUndelivered  = 30 * time.Minute // between runs of a plan task that no agent could be given
	briefGrace      = 2 * time.Minute  // how long an undelivered brief has to show it landed after all
	dispatchTimeout = 2 * time.Minute  // one dispatch or resume, whatever the tick has left
	maxDispatches   = 4                // dispatches and resumes of one plans pass; the rest wait for the next
	planPassTimeout = 10 * time.Minute // one plans pass
)

// projLock is a project's lock: one import, advance, block or park of it at a time. Taken before any worker's lock.
func (f *Fleet) projLock(id string) *sync.Mutex {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	if f.proj.locks == nil {
		f.proj.locks = map[string]*sync.Mutex{}
	}
	if f.proj.locks[id] == nil {
		f.proj.locks[id] = &sync.Mutex{}
	}
	return f.proj.locks[id]
}

// startPlans starts a plans pass beside the tick, unless one is still running, so a slow dispatch stalls neither the tick nor shutdown.
func (f *Fleet) startPlans(now time.Time) {
	if !f.proj.pass.TryLock() {
		return
	}
	started := f.goPass(&f.proj.wg, func(ctx context.Context) {
		defer f.proj.pass.Unlock()
		pctx, cancel := context.WithTimeout(ctx, planPassTimeout)
		defer cancel()
		f.tickPlans(pctx, now)
	})
	if !started {
		f.proj.pass.Unlock()
	}
}

// tickPlans reads plans that changed, releases and dispatches ready tasks, parks and resumes, and looks for loops.
func (f *Fleet) tickPlans(ctx context.Context, now time.Time) {
	f.markRead() // threads.go
	ps, err := f.db.Projects(false)
	if err != nil {
		f.Log("ledger: projects: %v", err)
		return
	}
	room := maxDispatches
	for _, p := range ps {
		if p.State == ledger.ProjectClosed {
			f.finishClose(ctx, p, now)
		}
		if p.State != ledger.ProjectActive {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if f.importDue(p.ID, now) {
			if err := f.importPlan(ctx, p, false, now); err != nil {
				f.importFailed(ctx, p, err, now)
			}
		}
		f.tellContacts(ctx, p)
		f.advanceWith(ctx, p.ID, now, &room)
		f.watchLead(ctx, p.ID, now)
		f.keepLeadTurns(p) // projecttime.go
		f.closeCheck(ctx, p.ID, now)
		if cur, err := f.db.Project(p.ID); err == nil { // closeCheck may have closed it
			f.nudgeLead(ctx, *cur, now)
		}
	}
	f.proj.mu.Lock()
	due := now.Sub(f.proj.loopAt) >= f.cfg.Projects.LoopCheck
	if due {
		f.proj.loopAt = now
	}
	f.proj.mu.Unlock()
	if due {
		f.checkLoops(ctx, slices.DeleteFunc(ps, func(p ledger.Project) bool { return p.State == ledger.ProjectClosed }), now)
	}
}

func (f *Fleet) importDue(id string, now time.Time) bool {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	if f.proj.importAt == nil {
		f.proj.importAt = map[string]time.Time{}
	}
	if now.Sub(f.proj.importAt[id]) < f.cfg.Projects.ImportEvery {
		return false
	}
	f.proj.importAt[id] = now
	return true
}

// importFailed tells the lead once per distinct failure to read its plan.
func (f *Fleet) importFailed(ctx context.Context, p ledger.Project, err error, now time.Time) {
	f.Log("project %s: import: %v", p.ID, err)
	f.proj.mu.Lock()
	if f.proj.importErr == nil {
		f.proj.importErr = map[string]string{}
	}
	seen := f.proj.importErr[p.ID] == err.Error()
	f.proj.importErr[p.ID] = err.Error()
	f.proj.mu.Unlock()
	if !seen {
		f.tellLead(ctx, p, fmt.Sprintf("fleetd could not import %s from %s: %v", p.PlanPath, p.Base, err), now)
	}
}

// AddProject registers a project and starts its lead on fleetd's machine; a lead that cannot start leaves the project without one.
func (f *Fleet) AddProject(ctx context.Context, in fleetapi.ProjectAdd, now time.Time) (*fleetapi.ProjectSummary, error) {
	if n := len(in.ID); n > fleetapi.MaxProjectID {
		return nil, fmt.Errorf("%w: project id %q has %d characters: at most %d are allowed", ErrBadInput, in.ID, n, fleetapi.MaxProjectID)
	}
	if !projectID.MatchString(in.ID) {
		return nil, fmt.Errorf("%w: project id %q: want lowercase letters, digits, . _ -", ErrBadInput, in.ID)
	}
	if in.Repo == "" || strings.Contains(in.Repo, "..") || strings.HasPrefix(in.Repo, "/") {
		return nil, fmt.Errorf("%w: repo %q: want a name relative to the code directory", ErrBadInput, in.Repo)
	}
	planPath := firstNonEmpty(in.Plan, f.cfg.Projects.PlanPath)
	if strings.HasPrefix(planPath, "/") || strings.Contains(planPath, "..") {
		return nil, fmt.Errorf("%w: plan %q: want a path inside the repo", ErrBadInput, planPath)
	}
	base := firstNonEmpty(in.Base, f.cfg.Projects.Base)
	if err := f.checkBase(ctx, f.cfg.Code+"/"+in.Repo, base); err != nil {
		return nil, err
	}
	contacts, err := f.contacts(in.Contacts)
	if err != nil {
		return nil, err
	}
	brief := strings.TrimSpace(in.Brief)
	if len(brief) > maxLeadBrief {
		return nil, fmt.Errorf("%w: a brief of %d bytes: at most %d", ErrBadInput, len(brief), maxLeadBrief)
	}
	if _, err := f.db.Project(in.ID); err == nil {
		return nil, fmt.Errorf("%w: project %s exists", ErrConflict, in.ID)
	}
	if err := f.leadNameFree(ctx, in.ID); err != nil { // leadname.go
		return nil, err
	}
	p := ledger.Project{ID: in.ID, Repo: in.Repo, PlanPath: planPath, Base: base,
		State: ledger.ProjectActive, Created: now, Updated: now}
	note, err := f.addWithLead(ctx, &p, contacts, brief)
	if err != nil {
		return nil, err
	}
	if err := f.importPlan(ctx, p, true, now); err != nil {
		note = append(note, "plan: "+err.Error())
	}
	f.advance(ctx, p.ID, now)
	s, err := f.projectSummary(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	s.Note = strings.Join(note, "; ")
	return s, nil
}

// addWithLead records a new project and starts its lead under the project's lock, so that a plans pass meanwhile does
// not take the lead for a missing one.
func (f *Fleet) addWithLead(ctx context.Context, p *ledger.Project, contacts []ledger.Contact, brief string) (note []string, _ error) {
	mu := f.projLock(p.ID)
	mu.Lock()
	defer mu.Unlock()
	if err := f.db.AddProject(*p, contacts, brief); err != nil {
		return nil, err
	}
	f.event("", "fleet.project_add", "", map[string]string{"project": p.ID, "repo": p.Repo})
	lead, err := f.startLead(ctx, *p)
	if err != nil {
		return []string{err.Error()}, nil
	}
	p.Lead = lead
	return nil, f.db.PutProject(*p)
}

// checkBase refuses a base git would not take as a ref name, or would read as an option.
func (f *Fleet) checkBase(ctx context.Context, dir, base string) error {
	if base == "" || strings.HasPrefix(base, "-") {
		return fmt.Errorf("%w: base %q: want a branch or ref name", ErrBadInput, base)
	}
	if safegit.CheckRef(base, true) != nil {
		return fmt.Errorf("%w: base %q is not a valid ref name", ErrBadInput, base)
	}
	return nil
}

// ImportPlan reads a project's plan from its base now, whether or not the base moved.
func (f *Fleet) ImportPlan(ctx context.Context, id string, now time.Time) error {
	p, err := f.db.Project(id)
	if err != nil {
		return notFoundProject(err)
	}
	if err := f.importPlan(ctx, *p, true, now); err != nil {
		return err
	}
	f.advance(ctx, id, now)
	return nil
}

// normSettings checks the plan's risky patterns and specs, and keeps them as they are matched; a bad one refuses the plan.
func normSettings(pl *ledger.Plan, s *plan.Settings) error {
	for i, r := range s.Risky {
		if err := CheckPattern(r); err != nil {
			return fmt.Errorf("plan: %w", err)
		}
		s.Risky[i] = normPattern(r)
	}
	if s.Specs != "" {
		if err := CheckPattern(s.Specs); err != nil {
			return fmt.Errorf("plan: specs: %w", err)
		}
		s.Specs = strings.Trim(strings.TrimSpace(s.Specs), "/")
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	pl.Settings = string(b)
	return nil
}

func notFoundProject(err error) error {
	if errors.Is(err, ledger.ErrNoProject) {
		return fmt.Errorf("%w: %v", ErrNoTask, err)
	}
	return err
}

// importPlan runs git show <base>:<plan_path> in the project's repo and imports it when the base commit changed (or force).
// A task with an agent on it that the plan dropped is cancelled, so its agent stops.
func (f *Fleet) importPlan(ctx context.Context, p ledger.Project, force bool, now time.Time) error {
	mu := f.projLock(p.ID)
	mu.Lock()
	defer mu.Unlock()
	if err := f.ProjectWritable(p.ID); err != nil {
		return err
	}
	if cur, err := f.db.Project(p.ID); err == nil {
		p.PlanCommit = cur.PlanCommit
	}
	// The plan merges build on: the push remote's base, fetched into fleetd's own clone, never the shared repo's refs.
	dir, commit, err := f.fetchBase(ctx, p.Repo, p.Base)
	if err != nil {
		return err
	}
	if commit == p.PlanCommit && !force {
		f.proj.mu.Lock()
		delete(f.proj.importErr, p.ID) // the fetch works again and this commit is already imported
		f.proj.mu.Unlock()
		return nil
	}
	data, err := f.git(ctx, dir, "show", "--end-of-options", commit+":"+p.PlanPath)
	if err != nil {
		return err
	}
	pl, s, err := plan.Parse([]byte(data), commit)
	if err != nil {
		return err
	}
	if s.Project != "" && s.Project != p.ID {
		return fmt.Errorf("plan: project %q, but this is project %s", s.Project, p.ID)
	}
	if err := normSettings(&pl, &s); err != nil {
		return err
	}
	before, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return err
	}
	if err := f.db.ImportPlan(p.ID, pl, now); err != nil {
		return err
	}
	f.proj.mu.Lock()
	delete(f.proj.importErr, p.ID)
	f.proj.mu.Unlock()
	f.event("", "fleet.plan_import", "", map[string]any{"project": p.ID, "commit": commit, "tasks": len(pl.Tasks)})
	kept := map[string]bool{}
	for _, t := range pl.Tasks {
		kept[t.ID] = true
	}
	for _, t := range before {
		if kept[t.ID] || t.Task == "" {
			continue
		}
		switch t.State {
		case ledger.PlanWorking, ledger.PlanBlocked:
		default:
			continue
		}
		if ft, err := f.db.Task(t.Task); err != nil || !ft.Closed.IsZero() {
			continue
		}
		err := f.Cancel(ctx, t.Task, leadOf(p), fmt.Sprintf("Plan task %s was dropped from the plan of project %s.", t.ID, p.ID), now)
		var held *Held
		if err != nil && !errors.As(err, &held) {
			f.Log("project %s: cancel dropped %s (%s): %v", p.ID, t.ID, t.Task, err)
		}
	}
	return nil
}

// planView is a project's plan tasks with the open links each still waits on, and the links whose target is gone.
type planView struct {
	tasks []ledger.PlanTask
	byID  map[string]*ledger.PlanTask
	links []ledger.TaskLink
	dead  []ledger.TaskLink // open, but their target was cancelled or removed from the plan
}

func (f *Fleet) planView(project string, now time.Time) (*planView, error) {
	ts, err := f.db.PlanTasks(project, "")
	if err != nil {
		return nil, err
	}
	v := &planView{tasks: ts, byID: map[string]*ledger.PlanTask{}}
	for i := range v.tasks {
		v.byID[v.tasks[i].ID] = &v.tasks[i]
	}
	links, err := f.db.Links(project, true)
	if err != nil {
		return nil, err
	}
	resolved := map[string]bool{}
	for _, l := range links {
		d := v.byID[l.Dst]
		switch {
		case d != nil && d.State == ledger.PlanMerged:
			if !resolved[l.Dst] {
				if _, err := f.db.ResolveLinks(project, l.Dst, now); err != nil {
					return nil, err
				}
				resolved[l.Dst] = true
			}
		case d == nil || d.State == ledger.PlanCancelled:
			v.dead = append(v.dead, l)
		default:
			v.links = append(v.links, l)
		}
	}
	return v, nil
}

// waits is what a plan task still waits on: open links of a kind ("" is both) whose target has not merged.
func (v *planView) waits(id, kind string) []ledger.TaskLink {
	var out []ledger.TaskLink
	for _, l := range v.links {
		if l.Src == id && (kind == "" || l.Kind == kind) {
			out = append(out, l)
		}
	}
	return out
}

// casPlan moves a plan task only if it is still in the state, and names the fleet task, that t says; false when it moved meanwhile.
func (f *Fleet) casPlan(t *ledger.PlanTask, u ledger.PlanTaskUpdate, now time.Time) bool {
	ok, err := f.db.UpdatePlanTaskIf(t.Project, t.ID, ledger.PlanTaskWas{State: t.State, Task: t.Task}, u, now)
	if err != nil {
		f.Log("ledger: plan task %s/%s: %v", t.Project, t.ID, err)
		return false
	}
	if !ok {
		return false
	}
	if u.State != nil {
		t.State = *u.State
	}
	if u.Task != nil {
		t.Task = *u.Task
	}
	if u.Session != nil {
		t.Session = *u.Session
	}
	if u.Tries != nil {
		t.Tries = *u.Tries
	}
	if u.Undelivered != nil {
		t.Undelivered = *u.Undelivered
	}
	if u.RetryAt != nil {
		t.RetryAt = *u.RetryAt
	}
	return true
}

// advance moves a project's plan tasks: release, unblock, park after waiting, resume, dispatch.
func (f *Fleet) advance(ctx context.Context, project string, now time.Time) {
	f.advanceWith(ctx, project, now, nil)
}

// advanceWith is advance spending room's dispatches and resumes; nil is no cap.
func (f *Fleet) advanceWith(ctx context.Context, project string, now time.Time, room *int) {
	mu := f.projLock(project)
	mu.Lock()
	defer mu.Unlock()
	p, err := f.db.Project(project)
	if err != nil || p.State == ledger.ProjectClosed {
		return
	}
	v, err := f.planView(project, now)
	if err != nil {
		f.Log("project %s: %v", project, err)
		return
	}
	freed := f.deadLinks(ctx, *p, v, now)
	var errs []error
	for i := range v.tasks {
		t := &v.tasks[i]
		switch t.State {
		case ledger.PlanWorking, ledger.PlanBlocked:
			if f.runEnded(ctx, *p, t, now) {
				continue
			}
		case ledger.PlanReady:
			if t.Task != "" {
				f.undelivered(ctx, *p, t, now)
			}
		}
		switch t.State {
		case ledger.PlanPlanned:
			if len(v.waits(t.ID, ledger.LinkDependsOn)) == 0 {
				f.casPlan(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady)}, now)
			}
		case ledger.PlanBlocked:
			ws := v.waits(t.ID, ledger.LinkBlockedOn)
			agent := f.agentOn(t)
			if len(ws) == 0 {
				// Nobody on it (its run ended or its agent left): runEnded moves it, never to working with nobody there.
				if agent != "" && f.casPlan(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Note: ptr("")}, now) {
					msg := fmt.Sprintf("What plan task %s was blocked on has landed: carry on.", t.ID)
					if dst, ok := freed[t.ID]; ok {
						msg = fmt.Sprintf("Plan task %s, which %s was blocked on, was dropped from the plan; the lead was told. Carry on with what you can, and ask the lead how to go on.", dst, t.ID)
					}
					f.fleetSays(ctx, agent, msg, now)
				}
				continue
			}
			since := ws[0].At
			for _, l := range ws {
				if l.At.After(since) {
					since = l.At
				}
			}
			if now.Sub(since) >= f.cfg.Projects.ParkAfter && agent != "" && f.idle(agent) {
				f.fleetSays(ctx, agent, fmt.Sprintf("Plan task %s has waited %s on %s: fleetd parks it now. Stop work on it; your session is kept and resumed when what it waits on lands.",
					t.ID, Dur(now.Sub(since)), ws[0].Dst), now)
				if err := f.park(ctx, t, agent, "", now); err != nil {
					f.Log("project %s: park %s: %v", project, t.ID, err)
				}
			}
		case ledger.PlanParked:
			if len(v.waits(t.ID, "")) == 0 && t.Tries < maxTries && f.take(room) {
				if err := f.resume(ctx, *p, t, now); err != nil {
					giveBack(room, err)
					var nf *NoFreeAgent
					if !errors.As(err, &nf) {
						f.unstartable(ctx, *p, t, err, now)
						errs = append(errs, fmt.Errorf("resume %s: %w", t.ID, err))
					}
				}
			}
		}
		if t.Tries >= maxTries && (t.State == ledger.PlanReady || t.State == ledger.PlanParked) {
			f.tellLeadReplan(ctx, *p, fmt.Sprintf("failed:%s:%d", t.ID, t.Tries), fmt.Sprintf("plan task %s ended without a report %d times (%s); fleetd stopped running it. "+
				"Run it again with fleetctl project dispatch %s %s, or re-plan it.", t.ID, t.Tries, firstNonEmpty(t.Note, "no note"), p.ID, t.ID), now)
		}
	}
	if f.cfg.Projects.Dispatch() {
		var runs []ledger.ProjectTask
		if slices.ContainsFunc(v.tasks, func(t ledger.PlanTask) bool { return t.State == ledger.PlanReady && t.Task == "" }) {
			if runs, err = f.db.ProjectTasks(project); err != nil {
				f.Log("project %s: its tasks: %v", project, err)
				return
			}
		}
		for i := range v.tasks {
			t := &v.tasks[i]
			if t.State != ledger.PlanReady || t.Task != "" || t.Tries >= maxTries || now.Before(t.RetryAt) || heldBack(*t, runs) {
				continue
			}
			if !f.take(room) {
				break
			}
			err := f.dispatch(ctx, *p, t, "", now)
			giveBack(room, err)
			var nf *NoFreeAgent
			if errors.As(err, &nf) {
				break // the rest wait for a free slot too
			}
			if err != nil {
				f.unstartable(ctx, *p, t, err, now) // rules.go
				errs = append(errs, fmt.Errorf("dispatch %s: %w", t.ID, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		f.Log("project %s: %v", project, err)
	}
}

func ptr[T any](v T) *T { return &v }

// giveBack returns what take spent on a task that is held because its repo's source is away: the projects after it have
// the pass's dispatches.
func giveBack(room *int, err error) {
	var held *NotFresh
	if room != nil && errors.As(err, &held) {
		*room++
	}
}

// take spends one of a pass's dispatches; nil room is no cap. None are left once shutdown begins.
func (f *Fleet) take(room *int) bool {
	if room == nil {
		return true
	}
	if *room <= 0 || f.stopping() {
		return false
	}
	*room--
	return true
}

// idle says an agent has no turn running: it may be parked without cutting it short.
func (f *Fleet) idle(agent string) bool {
	st := f.State(agent)
	return st.Phase != reconcile.Working && !st.TurnOpen
}

// runEnded catches a working or blocked plan task whose fleet task is gone, closed, or left by its agent; true when it moved.
func (f *Fleet) runEnded(ctx context.Context, p ledger.Project, t *ledger.PlanTask, now time.Time) bool {
	if t.Task == "" {
		return false
	}
	ft, err := f.db.Task(t.Task)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// A dispatch cut short (fleetd stopped mid-run) left a fleet task that was never recorded: run it again.
		if now.Sub(t.Updated) <= lostDispatch {
			return false
		}
		return f.casPlan(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady), Task: ptr(""), Note: ptr("task " + t.Task + " was never recorded")}, now)
	case err != nil:
		return false
	case !ft.Closed.IsZero():
		f.planTaskClosed(t.Task, ft.Outcome, now) // a close that did not reach it (rotate, a fleetd stopped between)
		return true
	case f.State(ft.Agent).Task != t.Task && now.Sub(t.Updated) > lostDispatch:
		if err := f.Close(ft.Agent, t.Task, "lost", "", "", now); err != nil {
			f.Log("project %s: close lost %s: %v", t.Project, t.Task, err)
		}
		return true
	case f.State(ft.Agent).Task == t.Task && now.Sub(ft.Assigned) > briefGrace:
		return f.undeliveredRun(ctx, p, t, ft, now)
	}
	return false
}

// undeliveredRun recovers a plan task's fleet task that was placed but never given its brief (fleetd stopped between):
// an idle agent is given its skills and brief now; otherwise it is closed undelivered, and undelivered runs it again.
func (f *Fleet) undeliveredRun(ctx context.Context, p ledger.Project, t *ledger.PlanTask, ft *ledger.Task, now time.Time) bool {
	if _, busy := starting.Load(skillKey{f, ft.ID}); busy {
		return false // a run of this fleetd is still giving it
	}
	if id, err := f.db.LastInstruction(ft.ID); err != nil || id > 0 {
		return false
	}
	if f.idle(ft.Agent) {
		from := leadOf(p)
		in := RunRequest{Brief: f.planBrief(ctx, p, t, t.Handoff), Repo: firstNonEmpty(t.Repo, p.Repo), From: from, Task: ft.ID,
			AdminWork: true, Project: p.ID, Milestone: t.Milestone, Item: t.ID, Skills: t.Skills, resumed: t.Handoff != ""}
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
		defer cancel()
		_, err := f.retried(dctx, in, RunReply{Task: ft.ID, Agent: ft.Agent}, f.OperatorAssigner(from), now)
		if err == nil {
			f.Log("project %s: gave %s its undelivered brief on %s", p.ID, ft.ID, ft.Agent)
			f.delivered(p, t, now)
			return true
		}
		f.Log("project %s: brief %s again on %s: %v", p.ID, ft.ID, ft.Agent, err)
		if cur, e := f.db.Task(ft.ID); e == nil && !cur.Closed.IsZero() {
			f.noteUndelivered(ft.ID, err, now)
			return true // start closed it undelivered
		}
	}
	if err := f.Close(ft.Agent, ft.ID, "undelivered", "", "", now); err != nil {
		f.Log("project %s: close undelivered %s: %v", p.ID, ft.ID, err)
		return false
	}
	return true
}

// undelivered settles a ready plan task whose brief did not get through: an agent that took it after all keeps it; else it is run again.
func (f *Fleet) undelivered(ctx context.Context, p ledger.Project, t *ledger.PlanTask, now time.Time) {
	ft, err := f.db.Task(t.Task)
	if err == nil && ft.Outcome == "undelivered" && f.briefLanded(ft) {
		if f.reopen(p, t, ft, now) {
			return
		}
	} else if err == nil && ft.Outcome == "undelivered" && now.Sub(ft.Closed) < briefGrace {
		return // the agent's first turn on it shows on the next tick or two
	}
	if err != nil || ft.Outcome != "undelivered" {
		f.casPlan(t, ledger.PlanTaskUpdate{Task: ptr("")}, now)
		return
	}
	if t.Undelivered == 0 && now.Sub(ft.Closed) > maxUndelivered { // from before fleetd counted them, or it was away: heldBack
		f.casPlan(t, ledger.PlanTaskUpdate{Task: ptr("")}, now)
		return
	}
	n := t.Undelivered + 1
	retry := now
	if n >= maxTries {
		retry = now.Add(min(briefGrace<<min(n-maxTries+1, 10), maxUndelivered))
	}
	if !f.casPlan(t, ledger.PlanTaskUpdate{Task: ptr(""), Undelivered: &n, RetryAt: &retry}, now) || n < maxTries {
		return
	}
	f.tellLeadOnce(ctx, p, undeliveredKey(t.ID), fmt.Sprintf("plan task %s could not be given to an agent %d times in a row (%s). fleetd goes on trying by itself, less and less often, up to every %s; "+
		"once the cause is gone, fleetctl project dispatch %s %s runs it at once. If its work is done or running as another task, say so, or it is done twice: fleetctl project task %s %s --by <task>",
		t.ID, n, firstNonEmpty(t.Note, "no note"), Dur(maxUndelivered), p.ID, t.ID, p.ID, t.ID), now)
}

func undeliveredKey(item string) string { return "undelivered:" + item + ":" }

// noteUndelivered says on the plan task why its fleet task, closed undelivered, did not get to its agent.
func (f *Fleet) noteUndelivered(task string, why error, now time.Time) {
	t, err := f.db.PlanTaskOf(task)
	if err != nil || t == nil || t.State != ledger.PlanReady {
		return
	}
	f.casPlan(t, ledger.PlanTaskUpdate{Note: ptr("task " + task + " did not get through: " + clip(oneLine(why.Error()), 500))}, now)
}

// delivered forgets the runs of a plan task that did not get to an agent, now that one did.
func (f *Fleet) delivered(p ledger.Project, t *ledger.PlanTask, now time.Time) {
	if t.Undelivered == 0 && t.RetryAt.IsZero() {
		return
	}
	u := ledger.PlanTaskUpdate{Undelivered: ptr(0), RetryAt: &time.Time{}}
	if t.Undelivered > 0 || notThrough.MatchString(t.Note) {
		u.Note = ptr("")
	}
	f.casPlan(t, u, now)
	if err := f.db.ForgetTold(p.ID, undeliveredKey(t.ID), nil); err != nil {
		f.Log("ledger: told %s: %v", p.ID, err)
	}
}

// briefLanded says a brief reported undelivered reached its agent anyway: it began a turn since, or wrote under the task.
func (f *Fleet) briefLanded(ft *ledger.Task) bool {
	if rs, err := f.db.TaskReports(ft.ID, 0); err == nil && len(rs) > 0 {
		return true
	}
	evs, err := f.db.EventsWhere(ledger.EventQuery{Agent: ft.Agent, Since: ft.Assigned, Kinds: []string{"UserPromptSubmit"}, Limit: 1})
	return err == nil && len(evs) > 0
}

// reopen gives a plan task's undelivered fleet task back to the agent that took it after all; false if that agent has other work.
func (f *Fleet) reopen(p ledger.Project, t *ledger.PlanTask, ft *ledger.Task, now time.Time) bool {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if f.State(ft.Agent).Task != "" {
		return false
	}
	if open, err := f.db.Tasks(true, ft.Agent, 1); err != nil || len(open) > 0 {
		return false
	}
	if !f.casPlan(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Note: ptr("")}, now) {
		return true
	}
	if err := f.assign(ft.Agent, ft.ID, ft.Assigner, now); err != nil {
		f.Log("project %s: reopen %s on %s: %v", p.ID, ft.ID, ft.Agent, err)
		return true // runEnded finds it closed and runs it again
	}
	if err := f.db.SetTaskAdminWork(ft.ID, f.adminWork(ft.Agent, ft.Assigner)); err != nil {
		f.Log("ledger: task admin work %s: %v", ft.ID, err)
	}
	f.planTaskStarted(p, t, ft.Agent, ft.ID)
	f.delivered(p, t, now)
	return true
}

// deadLinks lets go of blocks whose target was cancelled or removed, and tells the lead once of each, and of each blocker that keeps failing.
// It returns the blocked tasks it freed and what they had waited on.
func (f *Fleet) deadLinks(ctx context.Context, p ledger.Project, v *planView, now time.Time) map[string]string {
	freed := map[string]string{}
	for _, l := range v.dead {
		if err := f.db.ResolveLink(l.ID, now); err != nil {
			f.Log("ledger: resolve link %d: %v", l.ID, err)
			continue
		}
		freed[l.Src] = l.Dst
		f.tellLeadOnce(ctx, p, fmt.Sprintf("dead:%d", l.ID), fmt.Sprintf("plan task %s waited on %s, which was cancelled or dropped from the plan; fleetd let it go on. Decide how %s goes on without it.",
			l.Src, l.Dst, l.Src), now)
	}
	for _, l := range v.links {
		if d := v.byID[l.Dst]; d != nil && d.Tries >= maxTries && (d.State == ledger.PlanReady || d.State == ledger.PlanParked) {
			f.tellLeadReplan(ctx, p, fmt.Sprintf("failing:%d:%d", l.ID, d.Tries), fmt.Sprintf("plan task %s waits on %s, which failed %d times; decide: fleetctl project dispatch %s %s, or re-plan.",
				l.Src, l.Dst, d.Tries, p.ID, l.Dst), now)
		}
	}
	return freed
}

// tellLeadOnce tells the lead something once per key, across restarts.
func (f *Fleet) tellLeadOnce(ctx context.Context, p ledger.Project, key, text string, now time.Time) {
	f.tellLeadWith(ctx, p, key, func() string { return text }, now)
}

// tellLeadReplan is tellLeadOnce of what may need a new plan: it names the bases to plan from, fetched now.
func (f *Fleet) tellLeadReplan(ctx context.Context, p ledger.Project, key, text string, now time.Time) {
	f.tellLeadWith(ctx, p, key, func() string { return strings.TrimSpace(text + " " + f.leadBases(ctx, p)) }, now)
}

func (f *Fleet) tellLeadWith(ctx context.Context, p ledger.Project, key string, text func() string, now time.Time) {
	first, err := f.db.Told(p.ID, key, now)
	if err != nil {
		f.Log("ledger: told %s/%s: %v", p.ID, key, err)
		return
	}
	if first {
		f.tellLead(ctx, p, text(), now)
	}
}

// fleetSays tells an agent something on fleetd's behalf, as the orchestrator.
func (f *Fleet) fleetSays(ctx context.Context, agent, text string, now time.Time) {
	if err := f.send(ctx, f.cfg.Orchestrator.Name, agent, text, noTask, now); err != nil {
		var held *Held
		if !errors.As(err, &held) {
			f.Log("tell %s: %v", agent, err)
		}
	}
}

// leadOf is who a project's tasks report to: its lead's session.
func leadOf(p ledger.Project) string { return firstNonEmpty(p.Lead, leadName(p.ID)) }

// dispatch runs a plan task through the normal run path, with its brief, repo and skills, on a deadline of its own.
// A plan task that moved since t was read is left alone.
func (f *Fleet) dispatch(ctx context.Context, p ledger.Project, t *ledger.PlanTask, handoff string, now time.Time) error {
	id := TaskID(p.ID+" "+t.ID, now)
	was := *t
	// The plan task names its fleet task before the brief goes out: the agent may block or park at once.
	if !f.casPlan(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: &id, Session: ptr("")}, now) {
		return nil
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	rep, err := f.Run(dctx, RunRequest{Brief: f.planBrief(dctx, p, &was, firstNonEmpty(handoff, was.Handoff)), Repo: firstNonEmpty(t.Repo, p.Repo), From: leadOf(p),
		Task: id, AdminWork: true, Project: p.ID, Milestone: was.Milestone, Item: was.ID, Skills: was.Skills, Kind: was.Kind, Branch: was.Branch,
		resumed: firstNonEmpty(handoff, was.Handoff) != ""}, now)
	if err != nil {
		// A brief that went out and did not get through closed its task as undelivered; planTaskClosed keeps it named
		// until undelivered knows whether it landed. Anything else never reached an agent: back as it was.
		named := was.Task
		if ft, e := f.db.Task(id); e == nil && was.State == ledger.PlanReady && ft.Outcome == outcomeUndelivered {
			named = id // no agent could be started on it: undelivered counts it too
		}
		if !f.casPlan(t, ledger.PlanTaskUpdate{State: &was.State, Task: &named, Session: &was.Session}, now) {
			f.noteUndelivered(id, err, now)
			if cur, e := f.db.PlanTaskOf(id); e == nil && cur != nil {
				*t = *cur
			}
		}
		return err
	}
	if was.State == ledger.PlanParked {
		f.inheritBranch(was.Task, rep.Task)
	}
	f.planTaskStarted(p, t, rep.Agent, rep.Task)
	f.delivered(p, t, now)
	f.startedByRule(ctx, p, t, now)
	return nil
}

// planTaskStarted files a fleet task under its plan task and hands it what was held for it; its skills went with the run (giveSkills).
func (f *Fleet) planTaskStarted(p ledger.Project, t *ledger.PlanTask, agent, task string) {
	if err := f.db.SetTaskPlan(task, p.ID, t.Milestone, t.ID); err != nil {
		f.Log("ledger: task plan %s: %v", task, err)
	}
	f.handHeld(p.ID, t.ID, agent, task) // threads.go
	f.event(agent, "fleet.plan_dispatch", "", map[string]string{"project": p.ID, "item": t.ID, "task": task})
}

var briefPath = regexp.MustCompile(`^[A-Za-z0-9._/-]+\.(md|txt|markdown)$`)

// planBrief is the brief a plan task's agent gets: its brief (read from the base when it is a path), contract, links and how to block or park.
func (f *Fleet) planBrief(ctx context.Context, p ledger.Project, t *ledger.PlanTask, handoff string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan task %s of project %s", t.ID, p.ID)
	ms, _ := f.db.Milestones(p.ID)
	for _, m := range ms {
		if m.ID == t.Milestone {
			fmt.Fprintf(&b, ", milestone %s (%s)", m.ID, m.Title)
			if m.Contract != "" {
				fmt.Fprintf(&b, "; its contract is %s: build against it, and stub what is not there yet", m.Contract)
			}
		}
	}
	fmt.Fprintf(&b, ": %s. Base your branch on %s.\n\n", t.Title, p.Base)
	switch brief := strings.TrimSpace(t.Brief); {
	case brief == "":
	case briefPath.MatchString(brief):
		// From fleetd's clone, at the commit the plan came from: never the shared repo's refs.
		if text, err := f.git(ctx, f.cloneDir(p.Repo), "show", "--end-of-options", firstNonEmpty(p.PlanCommit, baseRef(p.Base))+":"+brief); err == nil {
			fmt.Fprintf(&b, "%s (from %s):\n\n%s\n\n", brief, p.Base, strings.TrimSpace(text))
		} else {
			fmt.Fprintf(&b, "Your brief is %s in the repo, on %s.\n\n", brief, p.Base)
		}
	default:
		b.WriteString(brief + "\n\n")
	}
	if handoff != "" {
		fmt.Fprintf(&b, "This task was parked; whoever left it wrote:\n\n%s\n\n", strings.TrimSpace(handoff))
	}
	fmt.Fprintf(&b, "If another task's work blocks you: fleetctl block --on <plan-task> \"<what you need>\" (add --park --handoff FILE to free your slot; fleetd resumes you when it lands). "+
		"Message the agent on another plan task: fleetctl tell <plan-task> --kind question \"...\". Report to %s.", leadOf(p))
	return b.String()
}

// planTaskClosed moves a plan task whose fleet task closed: done goes to review, even after a park; a run that ended without a report
// goes back to ready, counted; an undelivered brief stays named until undelivered knows whether it landed.
// It runs under the agent's lock, so it takes no project lock: every move is conditional on the plan task being as it was read.
func (f *Fleet) planTaskClosed(task, outcome string, now time.Time) {
	f.noteDone(task, outcome, now) // projectnotes.go
	pt, err := f.db.PlanTaskOf(task)
	if err != nil || pt == nil || pt.Task != task {
		return
	}
	var u ledger.PlanTaskUpdate
	switch {
	case outcome == "parked":
		return
	case outcome == "done" && slices.Contains([]string{ledger.PlanWorking, ledger.PlanBlocked, ledger.PlanParked}, pt.State):
		u = ledger.PlanTaskUpdate{State: ptr(ledger.PlanReview), Session: ptr(""), Tries: ptr(0)}
		if pt.State == ledger.PlanParked {
			u.Note = ptr("reported done after it was parked")
		}
	case pt.State != ledger.PlanWorking && pt.State != ledger.PlanBlocked:
		return // reviewed, merged or cancelled: whoever moved it there owns it
	case outcome == "undelivered":
		u = ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady), Note: ptr("the brief of task " + task + " did not get through")}
	default:
		u = ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady), Task: ptr(""), Tries: ptr(pt.Tries + 1), Note: ptr("task " + task + " closed: " + outcome)}
	}
	if !f.casPlan(pt, u, now) {
		return
	}
	if outcome == "done" {
		if err := f.db.ResolveLinksFrom(pt.Project, pt.ID, ledger.LinkBlockedOn, now); err != nil {
			f.Log("ledger: links from %s/%s: %v", pt.Project, pt.ID, err)
		}
	}
}

// myPlanTask is the open plan task an agent works now: its fleet task open, the plan task working or blocked.
func (f *Fleet) myPlanTask(agent string) (*ledger.PlanTask, error) {
	if err := f.known(agent); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	task := f.State(agent).Task
	if task == "" {
		return nil, fmt.Errorf("%w: %s has no task", ErrBadInput, agent)
	}
	pt, err := f.db.PlanTaskOf(task)
	if err != nil {
		return nil, err
	}
	if pt == nil {
		return nil, fmt.Errorf("%w: task %s is not a project's plan task", ErrBadInput, task)
	}
	if _, err := f.openTask(task); err != nil {
		return nil, err
	}
	if pt.State != ledger.PlanWorking && pt.State != ledger.PlanBlocked {
		return nil, fmt.Errorf("%w: plan task %s is %s, not working", ErrConflict, pt.ID, pt.State)
	}
	return pt, nil
}

// lockMyPlanTask is myPlanTask with its project's lock held; the caller unlocks.
func (f *Fleet) lockMyPlanTask(agent string) (*ledger.PlanTask, *sync.Mutex, error) {
	pt, err := f.myPlanTask(agent)
	if err != nil {
		return nil, nil, err
	}
	mu := f.projLock(pt.Project)
	mu.Lock()
	if pt, err = f.myPlanTask(agent); err != nil {
		mu.Unlock()
		return nil, nil, err
	}
	if err := f.ProjectWritable(pt.Project); err != nil {
		mu.Unlock()
		return nil, nil, err
	}
	return pt, mu, nil
}

// Block records that the asking agent's plan task waits on another, and tells the agent on that one.
func (f *Fleet) Block(ctx context.Context, b fleetapi.BlockRequest, now time.Time) (*fleetapi.TaskLink, error) {
	if strings.TrimSpace(b.Reason) == "" || b.On == "" {
		return nil, fmt.Errorf("%w: block needs --on and what you need", ErrBadInput)
	}
	me, mu, err := f.lockMyPlanTask(b.From)
	if err != nil {
		return nil, err
	}
	defer mu.Unlock()
	ref := b.On
	if !strings.Contains(ref, "/") {
		if pt, err := f.db.PlanTaskOf(ref); err == nil && pt != nil {
			ref = pt.Project + "/" + pt.ID // a fleet task id
		} else {
			ref = me.Project + "/" + ref
		}
	}
	_, dst, err := f.planTaskFor(b.From, ref, now)
	if err != nil && !errors.Is(err, ErrBadInput) {
		return nil, err
	}
	if err != nil || dst.Project != me.Project { // the same words for both: another project's ids are not told
		return nil, fmt.Errorf("%w: no plan task %q in project %s: a block stays inside one project", ErrBadInput, b.On, me.Project)
	}
	if dst.ID == me.ID {
		return nil, fmt.Errorf("%w: a task cannot block on itself", ErrBadInput)
	}
	switch dst.State {
	case ledger.PlanCancelled:
		return nil, fmt.Errorf("%w: plan task %s was cancelled; ask the lead how to go on without it", ErrConflict, dst.ID)
	case ledger.PlanMerged:
		return nil, fmt.Errorf("%w: plan task %s has merged: pull %s and carry on", ErrBadInput, dst.ID, firstNonEmpty(f.projectBase(me.Project), "the base"))
	}
	l := ledger.TaskLink{Project: me.Project, Src: me.ID, Dst: dst.ID, Kind: ledger.LinkBlockedOn, Reason: b.Reason, By: b.From, At: now}
	if l.ID, err = f.db.AddLink(l); err != nil {
		return nil, err
	}
	if me.State != ledger.PlanBlocked && !f.casPlan(me, ledger.PlanTaskUpdate{State: ptr(ledger.PlanBlocked), Note: ptr("blocked on " + dst.ID + ": " + b.Reason)}, now) {
		return nil, fmt.Errorf("%w: plan task %s moved; try again", ErrConflict, me.ID)
	}
	f.event(b.From, "fleet.block", "", map[string]string{"project": me.Project, "item": me.ID, "on": dst.ID})
	f.tellLeadOfBlock(me, dst.ID, b, now) // leadwake.go
	if _, err := f.SendThread(ctx, fleetapi.ThreadSend{From: b.From, To: me.Project + "/" + dst.ID, Kind: ledger.KindBlocker,
		Text: fmt.Sprintf("Plan task %s is blocked on your task %s: %s", me.ID, dst.ID, b.Reason)}, now); err != nil {
		f.Log("block %s: blocker message: %v", me.ID, err)
	}
	if b.Park {
		if err := f.park(ctx, me, b.From, b.Handoff, now); err != nil {
			return nil, err
		}
	}
	return &fleetapi.TaskLink{ID: l.ID, Src: l.Src, Dst: l.Dst, Kind: l.Kind, Reason: l.Reason, By: l.By, At: l.At}, nil
}

func (f *Fleet) projectBase(id string) string {
	if p, err := f.db.Project(id); err == nil {
		return p.Base
	}
	return ""
}

// Park frees the asking agent's slot; fleetd resumes its session when its links resolve. It needs an open block.
func (f *Fleet) Park(ctx context.Context, in fleetapi.ParkRequest, now time.Time) error {
	me, mu, err := f.lockMyPlanTask(in.From)
	if err != nil {
		return err
	}
	defer mu.Unlock()
	v, err := f.planView(me.Project, now)
	if err != nil {
		return err
	}
	if len(v.waits(me.ID, ledger.LinkBlockedOn)) == 0 {
		return fmt.Errorf("%w: plan task %s waits on nothing, so nothing would resume it: block first (fleetctl block --on <plan-task> \"...\" --park)", ErrBadInput, me.ID)
	}
	return f.park(ctx, me, in.From, in.Handoff, now)
}

// park records the session to resume and the handoff, then closes the task the way done does: the session is archived, the slot freed.
func (f *Fleet) park(ctx context.Context, t *ledger.PlanTask, agent, handoff string, now time.Time) error {
	sid := f.State(agent).SessionID
	u := ledger.PlanTaskUpdate{State: ptr(ledger.PlanParked), Session: &sid}
	if handoff != "" {
		u.Handoff = &handoff
	}
	if !f.casPlan(t, u, now) {
		return fmt.Errorf("%w: plan task %s moved before it could park", ErrConflict, t.ID)
	}
	f.event(agent, "fleet.park", sid, map[string]string{"project": t.Project, "item": t.ID, "task": t.Task})
	return f.Done(agent, t.Task, "parked", "", "", now)
}

// parkedTask is the task an agent parked while its session has not rotated yet, else "".
func (f *Fleet) parkedTask(agent string) string {
	if _, ok := f.cfg.Worker(agent); !ok {
		return ""
	}
	st := f.State(agent)
	if st.Task == "" {
		return ""
	}
	if t, err := f.db.Task(st.Task); err != nil || t.Closed.IsZero() || t.Outcome != "parked" {
		return ""
	}
	return st.Task
}

// parkedErr refuses what an agent sends or reports on a task it parked, until its session rotates.
func (f *Fleet) parkedErr(agent, task string) error {
	p := f.parkedTask(agent)
	if p == "" || task != "" && task != p {
		return nil
	}
	return fmt.Errorf("%w: task %s is parked: stop now, with no more commits, merges or reports; fleetd resumes it when what it waits on lands", ErrRefused, p)
}

// inheritBranch gives the task a parked plan task resumed as the branch the parked task had on record.
func (f *Fleet) inheritBranch(parked, task string) {
	if parked == "" {
		return
	}
	if t, err := f.db.Task(parked); err == nil && t.Branch != "" {
		if _, err := f.db.SetTaskBranch(task, t.Branch); err != nil {
			f.Log("ledger: task branch %s from %s: %v", task, parked, err)
		}
	}
}

// resume gives a parked task to an idle slot: its archived session restored there, or a fresh one with the handoff.
func (f *Fleet) resume(ctx context.Context, p ledger.Project, t *ledger.PlanTask, now time.Time) error {
	if t.Session != "" {
		for _, w := range f.cfg.WorkerNames() {
			if f.State(w).SessionID == t.Session {
				return nil // not archived yet: its agent is still finishing the turn it parked in
			}
		}
		if archiveID, err := f.db.SessionArchive(t.Session); err == nil && archiveID != "" {
			if ok, err := f.resumeSession(ctx, p, t, archiveID, now); ok || err != nil {
				return err
			}
		}
	}
	return f.dispatch(ctx, p, t, firstNonEmpty(t.Handoff, "(no handoff was left)"), now)
}

// resumeSession restores a parked session on an idle slot and gives it a new task for the plan task; false when the session
// cannot be resumed and the task should start fresh, an error when its repo's source is away. The slot is reserved under runMu, the session restored outside it.
func (f *Fleet) resumeSession(ctx context.Context, p ledger.Project, t *ledger.PlanTask, archiveID string, now time.Time) (bool, error) {
	m, err := archive.Load(f.archiveRoot(), archiveID)
	if err != nil {
		f.Log("project %s: resume %s: archive %s: %v", p.ID, t.ID, archiveID, err)
		return false, nil
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	from, repo := leadOf(p), firstNonEmpty(t.Repo, p.Repo)
	was := *t
	id := TaskID(p.ID+" "+t.ID, now)
	if _, _, err := f.freshStart(dctx, repo, p.ID, t.Branch); err != nil && !errors.Is(err, errNoBranch) { // before a slot is held for it
		return false, err
	}
	// The pick passes over a slot whose sibling holds another skill of one of these names, as Run's does.
	admin := f.OperatorAssigner(from)
	names, err := f.withRules(t.Skills, repo, t.Kind) // rules.go
	var want []taskSkill
	if err == nil {
		want, err = f.taskSkills(p.ID, from, names, admin, admin)
	}
	if err != nil {
		f.Log("project %s: resume %s: skills: %v", p.ID, t.ID, err)
		if f.unstartable(ctx, p, t, err, now) {
			return true, nil
		}
		if !f.casPlan(t, ledger.PlanTaskUpdate{Tries: ptr(t.Tries + 1), Note: ptr("resume: skills: " + err.Error())}, now) {
			f.Log("project %s: resume %s: the plan task moved before its try was counted", p.ID, t.ID)
		}
		return true, nil
	}
	f.runMu.Lock()
	agent := f.pickFor(m.Agent, repo, from, want, now)
	if agent == "" {
		f.runMu.Unlock()
		return true, nil // nobody is free: try again next tick, session and all
	}
	if !f.casPlan(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: &id, Session: ptr("")}, now) {
		f.runMu.Unlock()
		return true, nil
	}
	err = f.assign(agent, id, from, now)
	if err == nil {
		err = f.db.SetTaskAdminWork(id, f.adminWork(agent, from))
	}
	if err == nil {
		err = f.db.SetTaskRepo(id, repo)
	}
	if err == nil {
		err = f.db.SetTaskStart(id, t.Branch)
	}
	if err == nil && len(f.cfg.Skills.Library) > 0 && !f.Sandbox(agent) {
		err = f.db.SetTaskKind(id, t.Kind)
	}
	if err == nil {
		err = f.db.SetTaskPlan(id, p.ID, t.Milestone, t.ID)
	}
	if err == nil {
		f.inheritBranch(was.Task, id)
	}
	f.runMu.Unlock()
	if err != nil {
		f.Log("project %s: resume %s on %s: %v", p.ID, t.ID, agent, err)
		f.unreserve(t, was, agent, id, false, false, now)
		return true, nil
	}
	if f.Sandbox(agent) {
		names = t.Skills
	}
	want, err = f.taskSkills(p.ID, from, names, admin, admin && !f.Sandbox(agent))
	if err == nil {
		err = f.giveSkills(dctx, agent, id, want)
	}
	if err != nil {
		// Counted, so a resume whose skills never go in stops after maxTries instead of trying every tick.
		f.Log("project %s: resume %s: skills on %s: %v", p.ID, t.ID, agent, err)
		f.unreserve(t, was, agent, id, false, true, now)
		return true, nil
	}
	if identity.Base(agent) != identity.Base(m.Agent) && !f.hasDirs(dctx, agent, m) {
		f.Log("project %s: resume %s: %s lacks the session's working directories; starting it fresh", p.ID, t.ID, agent)
		f.unreserve(t, was, agent, id, false, false, now)
		return false, nil
	}
	note, err := f.handout(dctx, agent, repo, p.ID, id, from, false, now) // fresh.go: the repo and its host's mirror are current before it carries on
	if err != nil {
		f.Log("project %s: resume %s on %s: %v", p.ID, t.ID, agent, err)
		f.unreserve(t, was, agent, id, false, false, now)
		return true, nil
	}
	if err := f.restore(dctx, archiveID, agent, id, now); err != nil {
		f.Log("project %s: restore %s on %s: %v", p.ID, archiveID, agent, err)
		f.unreserve(t, was, agent, id, false, false, now)
		return false, nil
	}
	f.planTaskStarted(p, t, agent, id)
	f.startedByRule(ctx, p, t, now)
	text := fmt.Sprintf("Task %s from %s. You are resumed on plan task %s of project %s: what you parked for has landed. Carry on where you left off; report on this task id.",
		id, from, t.ID, p.ID)
	if note != "" {
		text += own("\n\n[fleetd] " + oneLine(note))
	}
	err = f.setModelNow(dctx, agent, "its task was not resumed", true) // the restored session starts on its agent's default
	if err == nil {
		err = f.tell(dctx, from, agent, text, id, now)
	}
	if err != nil {
		f.Log("project %s: resume note to %s: %v", p.ID, agent, err)
		f.unreserve(t, was, agent, id, true, true, now)
		return true, nil
	}
	f.event(agent, "fleet.resume", "", map[string]string{"project": p.ID, "item": t.ID, "task": id, "archive": archiveID})
	return true, nil
}

// unreserve rolls a resume back: the plan task parked again as it was, and the task it reserved closed. A session already
// restored there is ended with it (done, so the slot rotates). counted counts the try.
func (f *Fleet) unreserve(t *ledger.PlanTask, was ledger.PlanTask, agent, id string, restored, counted bool, now time.Time) {
	u := ledger.PlanTaskUpdate{State: &was.State, Task: &was.Task, Session: &was.Session}
	if counted {
		u.Tries = ptr(was.Tries + 1)
	}
	if !f.casPlan(t, u, now) {
		f.Log("project %s: resume %s: the plan task moved before it could be rolled back", t.Project, t.ID)
	}
	var err error
	if restored {
		err = f.Done(agent, id, "undelivered", "", "", now)
	} else {
		err = f.Close(agent, id, "undelivered", "", "", now)
	}
	if err != nil {
		f.Log("project %s: release %s on %s: %v", t.Project, id, agent, err)
	}
}

// pickFor picks a slot for a parked session that wants these skills: one of the container it parked in when one is free, else Pick's choice.
// Called under runMu.
func (f *Fleet) pickFor(parkedOn, repo, from string, want []taskSkill, now time.Time) string {
	pick := f.pickWith(repo, from, "", nil, want, now)
	if pick.Agent == "" {
		return ""
	}
	for _, c := range pick.Candidates {
		if c.Eligible && identity.Base(c.Agent) == identity.Base(parkedOn) {
			return c.Agent
		}
	}
	return pick.Agent
}

// hasDirs says a slot of another container has the session's working directory and the worktrees it left work in.
func (f *Fleet) hasDirs(ctx context.Context, agent string, m *archive.Manifest) bool {
	var dirs []string
	if m.Cwd != "" {
		dirs = append(dirs, m.Cwd)
	}
	for _, w := range m.KeptWorktrees() {
		dirs = append(dirs, w.Path)
	}
	if len(dirs) == 0 {
		return true
	}
	res, err := f.box(agent).Rsh(ctx, append([]string{"sh", "-c", `for d; do [ -d "$d" ] || exit 1; done`, "sh"}, dirs...), strings.NewReader(""), io.Discard)
	return err == nil && res.Exit == 0
}

// DispatchPlanTask runs a ready or parked plan task now, by the lead's hand, whatever auto_dispatch says; its tries start over.
func (f *Fleet) DispatchPlanTask(ctx context.Context, project, id string, now time.Time) (*fleetapi.PlanTask, error) {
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
	ts, err := f.db.PlanTasks(project, "")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(ts, func(t ledger.PlanTask) bool { return t.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("%w: no plan task %s in project %s", ErrNoTask, id, project)
	}
	t := &ts[i]
	switch t.State {
	case ledger.PlanReady:
		if !f.casPlan(t, ledger.PlanTaskUpdate{Task: ptr(""), Tries: ptr(0), Undelivered: ptr(0), RetryAt: &now}, now) { // RetryAt: couldNotGive
			return nil, fmt.Errorf("%w: plan task %s moved; try again", ErrConflict, id)
		}
		if err := f.db.ForgetTold(project, undeliveredKey(id), nil); err != nil {
			return nil, err
		}
		err = f.dispatch(ctx, *p, t, "", now)
	case ledger.PlanParked:
		if !f.casPlan(t, ledger.PlanTaskUpdate{Tries: ptr(0)}, now) {
			return nil, fmt.Errorf("%w: plan task %s moved; try again", ErrConflict, id)
		}
		err = f.resume(ctx, *p, t, now)
	default:
		return nil, fmt.Errorf("%w: plan task %s is %s; only a ready or parked one is dispatched", ErrConflict, id, t.State)
	}
	var nf *NoFreeAgent
	if errors.As(err, &nf) {
		return nil, fmt.Errorf("%w: %v", ErrConflict, err)
	}
	if err != nil {
		return nil, err
	}
	pt := fleetapi.PlanTask{ID: t.ID, Milestone: t.Milestone, Title: t.Title, State: t.State, Repo: firstNonEmpty(t.Repo, p.Repo), Task: t.Task}
	if cur, err := f.db.PlanTasks(project, ""); err == nil {
		for _, c := range cur {
			if c.ID == id {
				pt.State, pt.Task = c.State, c.Task
			}
		}
	}
	if ft, err := f.db.Task(pt.Task); err == nil && ft != nil {
		pt.Agent = ft.Agent
	}
	return &pt, nil
}

// loops are the rings of open links in a project: tasks waiting on each other.
func loops(v *planView) [][]string {
	edges := map[string][]string{}
	for _, l := range v.links {
		edges[l.Src] = append(edges[l.Src], l.Dst)
	}
	return plan.Cycles(edges)
}

// checkLoops tells each project's lead once about every new ring of blocked tasks; the ledger keeps what was told across restarts.
func (f *Fleet) checkLoops(ctx context.Context, ps []ledger.Project, now time.Time) {
	for _, p := range ps {
		v, err := f.planView(p.ID, now)
		if err != nil {
			continue
		}
		var live []string
		for _, ring := range loops(v) {
			key := "loop:" + strings.Join(ring, ",")
			live = append(live, key)
			first, err := f.db.Told(p.ID, key, now)
			if err != nil {
				f.Log("ledger: told %s/%s: %v", p.ID, key, err)
				continue
			}
			if first {
				f.event("", "fleet.loop", "", map[string]any{"project": p.ID, "tasks": ring})
				f.tellLead(ctx, p, fmt.Sprintf("plan tasks wait on each other in a loop: %s -> %s. Break it: unblock one (a stub against the contract) or re-plan. %s",
					strings.Join(ring, " -> "), ring[0], f.leadBases(ctx, p)), now)
			}
		}
		if err := f.db.ForgetTold(p.ID, "loop:", live); err != nil { // a loop that comes back is told again
			f.Log("ledger: forget loops of %s: %v", p.ID, err)
		}
	}
}

// ProjectList summarises every project; archived ones only with all.
func (f *Fleet) ProjectList(all bool) ([]fleetapi.ProjectSummary, error) {
	ps, err := f.db.Projects(all)
	if err != nil {
		return nil, err
	}
	out := make([]fleetapi.ProjectSummary, 0, len(ps))
	for _, p := range ps {
		s, err := f.projectSummary(context.Background(), p.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, nil
}

func (f *Fleet) projectSummary(ctx context.Context, id string) (*fleetapi.ProjectSummary, error) {
	d, err := f.projectDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	return &d.Summary, nil
}

// ProjectDetail is one project whole: milestones, tasks with what they wait on, links, merges and loops.
func (f *Fleet) ProjectDetail(id string) (*fleetapi.ProjectDetail, error) {
	return f.projectDetail(context.Background(), id)
}

func (f *Fleet) projectDetail(ctx context.Context, id string) (*fleetapi.ProjectDetail, error) {
	p, err := f.db.Project(id)
	if err != nil {
		return nil, notFoundProject(err)
	}
	v, err := f.planView(id, time.Now())
	if err != nil {
		return nil, err
	}
	ms, err := f.db.Milestones(id)
	if err != nil {
		return nil, err
	}
	allLinks, err := f.db.Links(id, false)
	if err != nil {
		return nil, err
	}
	merges, err := f.db.Merges(id, false)
	if err != nil {
		return nil, err
	}
	counts, _ := f.db.PeerCounts(id)
	s := fleetapi.ProjectSummary{ID: p.ID, Repo: p.Repo, Base: p.Base, Lead: p.Lead, LeadState: f.leadState(ctx, p.Lead), State: p.State,
		PlanCommit: p.PlanCommit, Milestones: []fleetapi.MilestoneSummary{}, Counts: map[string]int{}, Agents: []string{}, Updated: p.Updated,
		CloseAt: p.CloseAt, ClosedAt: p.ClosedAt, Outcome: p.Outcome, CloseReason: p.CloseReason, LeadSession: p.LeadSession}
	s.Source, s.Fetched = f.sourceView(ctx, p.Repo, p.Base) // fresh.go
	if p.State == ledger.ProjectClosed {
		s.LeadState = fleetapi.LeadArchived
		if a, err := f.db.LeadArchiveOf(id); err == nil && a != nil {
			s.LastLine = a.LastLine
		}
	}
	people, err := f.db.ProjectPeople(id)
	if err != nil {
		return nil, err
	}
	d := &fleetapi.ProjectDetail{Contacts: shownContacts(people.Contacts), Milestones: []fleetapi.Milestone{}, Tasks: []fleetapi.PlanTask{}, Links: []fleetapi.TaskLink{}, Merges: []fleetapi.Merge{}}
	mi := map[string]int{}
	for _, m := range ms {
		mi[m.ID] = len(s.Milestones)
		s.Milestones = append(s.Milestones, fleetapi.MilestoneSummary{ID: m.ID, Title: m.Title, State: m.State})
		d.Milestones = append(d.Milestones, fleetapi.Milestone{ID: m.ID, Ord: m.Ord, Title: m.Title, Goal: m.Goal, Contract: m.Contract, State: m.State})
	}
	for _, t := range v.tasks {
		s.Counts[t.State]++
		if i, ok := mi[t.Milestone]; ok && t.State != ledger.PlanCancelled {
			s.Milestones[i].Total++
			if t.State == ledger.PlanMerged {
				s.Milestones[i].Done++
			}
		}
		pt := fleetapi.PlanTask{ID: t.ID, Milestone: t.Milestone, Title: t.Title, Brief: t.Brief, State: t.State, Repo: firstNonEmpty(t.Repo, p.Repo),
			Task: t.Task, Note: t.Note, Skills: t.Skills, Updated: t.Updated, Messages: counts[t.Task]}
		for _, l := range v.waits(t.ID, "") {
			pt.WaitsOn = append(pt.WaitsOn, l.Dst)
		}
		if t.Task != "" {
			if ft, err := f.db.Task(t.Task); err == nil && ft != nil {
				pt.Agent, pt.Branch = ft.Agent, ft.Branch
				if ft.Closed.IsZero() && !slices.Contains(s.Agents, ft.Agent) {
					s.Agents = append(s.Agents, ft.Agent)
				}
			}
			if snaps, err := f.db.Snapshots(t.Task); err == nil && len(snaps) > 0 {
				last := snaps[len(snaps)-1]
				pt.Files, pt.Added, pt.Deleted = last.Files, last.Added, last.Deleted
				if pt.Branch == "" {
					pt.Branch = last.Branch
				}
			}
		}
		d.Tasks = append(d.Tasks, pt)
	}
	s.Blocked, s.Parked = s.Counts[ledger.PlanBlocked], s.Counts[ledger.PlanParked]
	for _, l := range allLinks {
		d.Links = append(d.Links, fleetapi.TaskLink{ID: l.ID, Src: l.Src, Dst: l.Dst, Kind: l.Kind, Reason: l.Reason, By: l.By, At: l.At, Resolved: l.Resolved})
	}
	for _, m := range merges {
		switch m.State {
		case ledger.MergeWaiting, ledger.MergeReady, ledger.MergeRunning:
			s.Queue++
		}
		d.Merges = append(d.Merges, fleetapi.Merge{ID: m.ID, Project: m.Project, Item: m.Item, Task: m.Task, Repo: m.Repo, Branch: m.Branch,
			Base: m.Base, State: m.State, Review: m.Review, ReviewNote: m.ReviewNote, CI: m.CI, CIJob: m.CIJob, Risky: m.Risky,
			Approval: m.Approval, At: m.At, Updated: m.Updated, MergeCommit: m.MergeCommit, Error: m.Error})
	}
	if as, err := f.db.Approvals(ledger.Pending, 0); err == nil {
		for _, a := range as {
			if a.Project == id && a.Kind != ledger.ApprovalMemory {
				s.Approvals++
			}
		}
	}
	if js, err := f.db.Jobs(ledger.JobQuery{Project: id, States: []string{ledger.JobQueued, ledger.JobStarting, ledger.JobRunning}}); err == nil {
		for _, j := range js {
			if j.State == ledger.JobQueued {
				s.JobsQueued++
			} else {
				s.Jobs++
			}
		}
	}
	d.Loops = loops(v)
	d.Summary = s
	return d, nil
}
