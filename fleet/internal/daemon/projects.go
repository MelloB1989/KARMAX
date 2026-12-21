package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/plan"
)

// projState is the projects core's state: the lead desk, when each plan was last read, and the loops leads were told of.
type projState struct {
	mu        sync.Mutex
	desk      LeadDesk
	importAt  map[string]time.Time
	importErr map[string]string
	loopAt    time.Time
	told      map[string]bool
}

var projectID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

// tickPlans reads plans that changed, releases and dispatches ready tasks, parks and resumes, and looks for loops.
func (f *Fleet) tickPlans(ctx context.Context, now time.Time) {
	f.markRead() // threads.go
	ps, err := f.db.Projects(false)
	if err != nil {
		f.Log("ledger: projects: %v", err)
		return
	}
	for _, p := range ps {
		if p.State != ledger.ProjectActive {
			continue
		}
		if f.importDue(p.ID, now) {
			if err := f.importPlan(ctx, p, false, now); err != nil {
				f.importFailed(ctx, p, err, now)
			}
		}
		f.advance(ctx, p.ID, now)
	}
	f.proj.mu.Lock()
	due := now.Sub(f.proj.loopAt) >= f.cfg.Projects.LoopCheck
	if due {
		f.proj.loopAt = now
	}
	f.proj.mu.Unlock()
	if due {
		f.checkLoops(ctx, ps, now)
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
	if _, err := f.db.Project(in.ID); err == nil {
		return nil, fmt.Errorf("%w: project %s exists", ErrConflict, in.ID)
	}
	p := ledger.Project{ID: in.ID, Repo: in.Repo, PlanPath: planPath, Base: firstNonEmpty(in.Base, f.cfg.Projects.Base),
		State: ledger.ProjectActive, Created: now, Updated: now}
	if err := f.db.PutProject(p); err != nil {
		return nil, err
	}
	f.event("", "fleet.project_add", "", map[string]string{"project": p.ID, "repo": p.Repo})
	var note []string
	if lead, err := f.startLead(ctx, p); err != nil {
		note = append(note, err.Error())
	} else {
		p.Lead = lead
		if err := f.db.PutProject(p); err != nil {
			return nil, err
		}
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

func notFoundProject(err error) error {
	if errors.Is(err, ledger.ErrNoProject) {
		return fmt.Errorf("%w: %v", ErrNoTask, err)
	}
	return err
}

// importPlan runs git show <base>:<plan_path> in the project's repo and imports it when the base commit changed (or force).
func (f *Fleet) importPlan(ctx context.Context, p ledger.Project, force bool, now time.Time) error {
	dir := f.cfg.Code + "/" + p.Repo
	out, err := f.git(ctx, dir, "rev-parse", "--verify", p.Base+"^{commit}")
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(out)
	if commit == p.PlanCommit && !force {
		return nil
	}
	data, err := f.git(ctx, dir, "show", commit+":"+p.PlanPath)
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
	if err := f.db.ImportPlan(p.ID, pl, now); err != nil {
		return err
	}
	f.proj.mu.Lock()
	delete(f.proj.importErr, p.ID)
	f.proj.mu.Unlock()
	f.event("", "fleet.plan_import", "", map[string]any{"project": p.ID, "commit": commit, "tasks": len(pl.Tasks)})
	return nil
}

// planView is a project's plan tasks with the open links each still waits on.
type planView struct {
	tasks []ledger.PlanTask
	byID  map[string]*ledger.PlanTask
	links []ledger.TaskLink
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
		if d := v.byID[l.Dst]; d != nil && d.State == ledger.PlanMerged {
			if !resolved[l.Dst] {
				if _, err := f.db.ResolveLinks(project, l.Dst, now); err != nil {
					return nil, err
				}
				resolved[l.Dst] = true
			}
			continue
		}
		v.links = append(v.links, l)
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

// advance moves a project's plan tasks: release, unblock, park after waiting, resume, dispatch.
func (f *Fleet) advance(ctx context.Context, project string, now time.Time) {
	p, err := f.db.Project(project)
	if err != nil {
		return
	}
	v, err := f.planView(project, now)
	if err != nil {
		f.Log("project %s: %v", project, err)
		return
	}
	set := func(t *ledger.PlanTask, u ledger.PlanTaskUpdate) {
		if err := f.db.UpdatePlanTask(project, t.ID, u, now); err != nil {
			f.Log("ledger: plan task %s/%s: %v", project, t.ID, err)
		}
		if u.State != nil {
			t.State = *u.State
		}
	}
	for i := range v.tasks {
		t := &v.tasks[i]
		switch t.State {
		case ledger.PlanWorking:
			// A dispatch cut short (fleetd stopped mid-run) left a fleet task that was never recorded: run it again.
			if t.Task != "" && now.Sub(t.Updated) > lostDispatch {
				if _, err := f.db.Task(t.Task); errors.Is(err, sql.ErrNoRows) {
					set(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady), Task: ptr("")})
					t.Task = ""
				}
			}
		case ledger.PlanPlanned:
			if len(v.waits(t.ID, ledger.LinkDependsOn)) == 0 {
				set(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady)})
			}
		case ledger.PlanBlocked:
			ws := v.waits(t.ID, ledger.LinkBlockedOn)
			if len(ws) == 0 {
				set(t, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Note: ptr("")})
				if agent := f.agentOn(t); agent != "" {
					f.fleetSays(ctx, agent, fmt.Sprintf("What plan task %s was blocked on has landed: carry on.", t.ID), now)
				}
				continue
			}
			since := ws[0].At
			for _, l := range ws {
				if l.At.After(since) {
					since = l.At
				}
			}
			if now.Sub(since) >= f.cfg.Projects.ParkAfter {
				if agent := f.agentOn(t); agent != "" {
					if err := f.park(ctx, t, agent, "", now); err != nil {
						f.Log("project %s: park %s: %v", project, t.ID, err)
					}
				}
			}
		case ledger.PlanParked:
			if len(v.waits(t.ID, "")) == 0 {
				f.resume(ctx, *p, t, now)
			}
		}
	}
	if !f.cfg.Projects.Dispatch() {
		return
	}
	for i := range v.tasks {
		if t := &v.tasks[i]; t.State == ledger.PlanReady && t.Task == "" {
			if err := f.dispatch(ctx, *p, t, "", now); err != nil {
				var nf *NoFreeAgent
				if !errors.As(err, &nf) {
					f.Log("project %s: dispatch %s: %v", project, t.ID, err)
				}
				return // the rest wait for a free slot too
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }

// lostDispatch is how long a plan task may name a fleet task the ledger never recorded.
const lostDispatch = 10 * time.Minute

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

// dispatch runs a plan task through the normal run path, with its brief, repo and skills.
func (f *Fleet) dispatch(ctx context.Context, p ledger.Project, t *ledger.PlanTask, handoff string, now time.Time) error {
	id := TaskID(p.ID+" "+t.ID, now)
	// The plan task names its fleet task before the brief goes out: the agent may block or park at once.
	if err := f.db.UpdatePlanTask(p.ID, t.ID, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: &id, Session: ptr("")}, now); err != nil {
		return err
	}
	rep, err := f.Run(ctx, RunRequest{Brief: f.planBrief(ctx, p, t, handoff), Repo: firstNonEmpty(t.Repo, p.Repo), From: leadOf(p),
		Task: id, AdminWork: true}, now)
	if err != nil {
		back := ledger.PlanReady
		if t.State == ledger.PlanParked {
			back = ledger.PlanParked
		}
		_ = f.db.UpdatePlanTask(p.ID, t.ID, ledger.PlanTaskUpdate{State: &back, Task: ptr(t.Task), Session: ptr(t.Session)}, now)
		return err
	}
	f.planTaskStarted(p, t, rep.Agent, rep.Task)
	t.State, t.Task = ledger.PlanWorking, rep.Task
	return nil
}

// planTaskStarted files a fleet task under its plan task and hands it what was held for it.
func (f *Fleet) planTaskStarted(p ledger.Project, t *ledger.PlanTask, agent, task string) {
	if err := f.db.SetTaskPlan(task, p.ID, t.Milestone, t.ID); err != nil {
		f.Log("ledger: task plan %s: %v", task, err)
	}
	if err := f.db.SetTaskSkills(task, t.Skills); err != nil {
		f.Log("ledger: task skills %s: %v", task, err)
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
		if text, err := f.git(ctx, f.cfg.Code+"/"+p.Repo, "show", p.Base+":"+brief); err == nil {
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

// planTaskClosed moves a plan task whose fleet task closed: done goes to review, a lost run back to ready.
func (f *Fleet) planTaskClosed(task, outcome string, now time.Time) {
	pt, err := f.db.PlanTaskOf(task)
	if err != nil || pt == nil || pt.Task != task {
		return
	}
	if pt.State != ledger.PlanWorking && pt.State != ledger.PlanBlocked {
		return // parked, reviewed or merged: whoever moved it there owns it
	}
	u := ledger.PlanTaskUpdate{}
	switch outcome {
	case "done":
		u.State = ptr(ledger.PlanReview)
	case "undelivered", "superseded":
		u.State, u.Task = ptr(ledger.PlanReady), ptr("")
	default:
		// Ready again, but kept off auto-dispatch until the lead looks: Task still names the run that ended.
		u.State, u.Note = ptr(ledger.PlanReady), ptr("task "+task+" closed: "+outcome)
	}
	if err := f.db.UpdatePlanTask(pt.Project, pt.ID, u, now); err != nil {
		f.Log("ledger: plan task %s/%s: %v", pt.Project, pt.ID, err)
	}
}

// myPlanTask is the plan task an agent works now.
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
	return pt, nil
}

// Block records that the asking agent's plan task waits on another, and tells the agent on that one.
func (f *Fleet) Block(ctx context.Context, b fleetapi.BlockRequest, now time.Time) (*fleetapi.TaskLink, error) {
	if strings.TrimSpace(b.Reason) == "" || b.On == "" {
		return nil, fmt.Errorf("%w: block needs --on and what you need", ErrBadInput)
	}
	me, err := f.myPlanTask(b.From)
	if err != nil {
		return nil, err
	}
	ref := b.On
	if !strings.Contains(ref, "/") {
		if pt, err := f.db.PlanTaskOf(ref); err == nil && pt != nil {
			ref = pt.Project + "/" + pt.ID // a fleet task id
		} else {
			ref = me.Project + "/" + ref
		}
	}
	_, dst, err := f.planTaskFor(b.From, ref, now)
	if err != nil {
		return nil, err
	}
	if dst.Project != me.Project {
		return nil, fmt.Errorf("%w: %s is in project %s; a block stays inside one project", ErrBadInput, b.On, dst.Project)
	}
	if dst.ID == me.ID {
		return nil, fmt.Errorf("%w: a task cannot block on itself", ErrBadInput)
	}
	l := ledger.TaskLink{Project: me.Project, Src: me.ID, Dst: dst.ID, Kind: ledger.LinkBlockedOn, Reason: b.Reason, By: b.From, At: now}
	if l.ID, err = f.db.AddLink(l); err != nil {
		return nil, err
	}
	if err := f.db.UpdatePlanTask(me.Project, me.ID, ledger.PlanTaskUpdate{State: ptr(ledger.PlanBlocked), Note: ptr("blocked on " + dst.ID + ": " + b.Reason)}, now); err != nil {
		return nil, err
	}
	f.event(b.From, "fleet.block", "", map[string]string{"project": me.Project, "item": me.ID, "on": dst.ID})
	if _, err := f.SendThread(ctx, fleetapi.ThreadSend{From: b.From, To: me.Project + "/" + dst.ID, Kind: ledger.KindBlocker,
		Text: fmt.Sprintf("Plan task %s is blocked on your task %s: %s", me.ID, dst.ID, b.Reason)}, now); err != nil {
		f.Log("block %s: blocker message: %v", me.ID, err)
	}
	if b.Park {
		me.State = ledger.PlanBlocked
		if err := f.park(ctx, me, b.From, b.Handoff, now); err != nil {
			return nil, err
		}
	}
	return &fleetapi.TaskLink{ID: l.ID, Src: l.Src, Dst: l.Dst, Kind: l.Kind, Reason: l.Reason, By: l.By, At: l.At}, nil
}

// Park frees the asking agent's slot; fleetd resumes its session when its links resolve.
func (f *Fleet) Park(ctx context.Context, in fleetapi.ParkRequest, now time.Time) error {
	me, err := f.myPlanTask(in.From)
	if err != nil {
		return err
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
	if err := f.db.UpdatePlanTask(t.Project, t.ID, u, now); err != nil {
		return err
	}
	t.State = ledger.PlanParked
	f.event(agent, "fleet.park", sid, map[string]string{"project": t.Project, "item": t.ID, "task": t.Task})
	return f.Done(agent, t.Task, "parked", "", "", now)
}

// resume gives a parked task to an idle slot: its archived session restored there, or a fresh one with the handoff.
func (f *Fleet) resume(ctx context.Context, p ledger.Project, t *ledger.PlanTask, now time.Time) {
	if t.Session != "" {
		for _, w := range f.cfg.WorkerNames() {
			if f.State(w).SessionID == t.Session {
				return // not archived yet: its agent is still finishing the turn it parked in
			}
		}
		if archiveID, err := f.db.SessionArchive(t.Session); err == nil && archiveID != "" {
			if ok := f.resumeSession(ctx, p, t, archiveID, now); ok {
				return
			}
		}
	}
	if err := f.dispatch(ctx, p, t, firstNonEmpty(t.Handoff, "(no handoff was left)"), now); err != nil {
		var nf *NoFreeAgent
		if !errors.As(err, &nf) {
			f.Log("project %s: resume %s fresh: %v", p.ID, t.ID, err)
		}
	}
}

// resumeSession restores a parked session on an idle slot and gives it a new task for the plan task; false if no slot took it.
func (f *Fleet) resumeSession(ctx context.Context, p ledger.Project, t *ledger.PlanTask, archiveID string, now time.Time) bool {
	from, repo := leadOf(p), firstNonEmpty(t.Repo, p.Repo)
	f.runMu.Lock()
	pick := f.pickAmong(repo, from, "", nil, now)
	if pick.Agent == "" {
		f.runMu.Unlock()
		return true // nobody is free: try again next tick, session and all
	}
	if err := f.Restore(ctx, archiveID, pick.Agent, now); err != nil {
		f.runMu.Unlock()
		f.Log("project %s: restore %s on %s: %v", p.ID, archiveID, pick.Agent, err)
		return false
	}
	id := TaskID(p.ID+" "+t.ID, now)
	err := f.db.UpdatePlanTask(p.ID, t.ID, ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: &id, Session: ptr("")}, now)
	if err == nil {
		err = f.assign(pick.Agent, id, from, now)
	}
	if err == nil {
		err = f.db.SetTaskRepo(id, repo)
	}
	f.runMu.Unlock()
	if err != nil {
		f.Log("project %s: resume %s: %v", p.ID, t.ID, err)
		return true
	}
	f.planTaskStarted(p, t, pick.Agent, id)
	text := fmt.Sprintf("Task %s from %s. You are resumed on plan task %s of project %s: what you parked for has landed. Carry on where you left off; report on this task id.",
		id, from, t.ID, p.ID)
	if err := f.tell(ctx, from, pick.Agent, text, id, now); err != nil {
		f.Log("project %s: resume note to %s: %v", p.ID, pick.Agent, err)
	}
	f.event(pick.Agent, "fleet.resume", "", map[string]string{"project": p.ID, "item": t.ID, "task": id, "archive": archiveID})
	return true
}

// loops are the rings of open links in a project: tasks waiting on each other.
func loops(v *planView) [][]string {
	edges := map[string][]string{}
	for _, l := range v.links {
		edges[l.Src] = append(edges[l.Src], l.Dst)
	}
	return plan.Cycles(edges)
}

// checkLoops tells each project's lead once about every new ring of blocked tasks.
func (f *Fleet) checkLoops(ctx context.Context, ps []ledger.Project, now time.Time) {
	live := map[string]bool{}
	for _, p := range ps {
		v, err := f.planView(p.ID, now)
		if err != nil {
			continue
		}
		for _, ring := range loops(v) {
			key := p.ID + ":" + strings.Join(ring, ",")
			live[key] = true
			f.proj.mu.Lock()
			if f.proj.told == nil {
				f.proj.told = map[string]bool{}
			}
			told := f.proj.told[key]
			f.proj.told[key] = true
			f.proj.mu.Unlock()
			if !told {
				f.event("", "fleet.loop", "", map[string]any{"project": p.ID, "tasks": ring})
				f.tellLead(ctx, p, fmt.Sprintf("plan tasks wait on each other in a loop: %s -> %s. Break it: unblock one (a stub against the contract) or re-plan.",
					strings.Join(ring, " -> "), ring[0]), now)
			}
		}
	}
	f.proj.mu.Lock()
	for k := range f.proj.told {
		if !live[k] {
			delete(f.proj.told, k) // a loop that comes back is told again
		}
	}
	f.proj.mu.Unlock()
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
		PlanCommit: p.PlanCommit, Milestones: []fleetapi.MilestoneSummary{}, Counts: map[string]int{}, Agents: []string{}, Updated: p.Updated}
	d := &fleetapi.ProjectDetail{Milestones: []fleetapi.Milestone{}, Tasks: []fleetapi.PlanTask{}, Links: []fleetapi.TaskLink{}, Merges: []fleetapi.Merge{}}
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
			if a.Project == id {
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
