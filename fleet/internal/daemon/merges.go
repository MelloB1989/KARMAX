package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/plan"
)

// mergeState is the merge pipeline's state: KARMAX's asks, one merge at a time per repo, and the sync-back hook.
type mergeState struct {
	mu    sync.Mutex
	asks  Asks
	repos map[string]*sync.Mutex
	// syncBack, when set, brings a task's branch from its agent's host into fleetd's canonical repo first.
	syncBack func(ctx context.Context, t *ledger.Task) error
}

// gitTimeout bounds one git step of the pipeline; a push or fetch over the network included.
const gitTimeout = 5 * time.Minute

// verdictLine is the reviewer's answer: VERDICT: pass, or VERDICT: changes <what must change>.
var verdictLine = regexp.MustCompile(`(?im)^[\s>*_` + "`" + `]*VERDICT:\s*(pass|changes)\b[\s:—-]*(.*)$`)

// SetSyncBack sets how a task's branch comes back from a remote host before its merge is queued or run.
func (f *Fleet) SetSyncBack(fn func(ctx context.Context, t *ledger.Task) error) {
	f.merges.mu.Lock()
	defer f.merges.mu.Unlock()
	f.merges.syncBack = fn
}

func (f *Fleet) syncBack(ctx context.Context, t *ledger.Task) error {
	f.merges.mu.Lock()
	fn := f.merges.syncBack
	f.merges.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, t)
}

// repoLock is held while one merge of a repo rebases, fast-forwards and pushes.
func (f *Fleet) repoLock(repo string) *sync.Mutex {
	f.merges.mu.Lock()
	defer f.merges.mu.Unlock()
	if f.merges.repos == nil {
		f.merges.repos = map[string]*sync.Mutex{}
	}
	if f.merges.repos[repo] == nil {
		f.merges.repos[repo] = &sync.Mutex{}
	}
	return f.merges.repos[repo]
}

// MergeList lists merges, a project's or every one; open keeps those not merged, failed or cancelled.
func (f *Fleet) MergeList(project string, open bool) ([]fleetapi.Merge, error) {
	ms, err := f.db.Merges(project, open)
	if err != nil {
		return nil, err
	}
	out := make([]fleetapi.Merge, 0, len(ms))
	for _, m := range ms {
		out = append(out, apiMerge(m))
	}
	return out, nil
}

func apiMerge(m ledger.Merge) fleetapi.Merge {
	return fleetapi.Merge{ID: m.ID, Project: m.Project, Item: m.Item, Task: m.Task, Repo: m.Repo, Branch: m.Branch, Base: m.Base,
		State: m.State, Review: m.Review, ReviewNote: m.ReviewNote, CI: m.CI, CIJob: m.CIJob, Risky: m.Risky, Approval: m.Approval,
		At: m.At, Updated: m.Updated, MergeCommit: m.MergeCommit, Error: m.Error}
}

// mergeTarget is what a merge request names: its project, its plan task (nil for a plain task) and the fleet task with the branch.
func (f *Fleet) mergeTarget(project, task string) (*ledger.Project, *ledger.PlanTask, *ledger.Task, error) {
	if task == "" {
		return nil, nil, nil, fmt.Errorf("%w: a merge names a task", ErrBadInput)
	}
	if project == "" {
		project, _ = f.db.TaskProject(task)
	}
	if project == "" {
		return nil, nil, nil, fmt.Errorf("%w: name the project (--project): task %s is in none", ErrBadInput, task)
	}
	p, err := f.db.Project(project)
	if err != nil {
		return nil, nil, nil, notFoundProject(err)
	}
	pts, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return nil, nil, nil, err
	}
	var pt *ledger.PlanTask
	for i := range pts {
		if pts[i].ID == task || (pts[i].Task == task && task != "") {
			pt = &pts[i]
			break
		}
	}
	id := task
	if pt != nil {
		id = pt.Task
		if id == "" {
			return nil, nil, nil, fmt.Errorf("%w: plan task %s has no fleet task yet", ErrConflict, pt.ID)
		}
	}
	ft, err := f.db.Task(id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, fmt.Errorf("%w %s", ErrNoTask, id)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if pt == nil {
		if tp, _ := f.db.TaskProject(id); tp != p.ID {
			return nil, nil, nil, fmt.Errorf("%w: task %s is not project %s's", ErrBadInput, id, p.ID)
		}
	}
	return p, pt, ft, nil
}

// openMerge is the open merge of a plan task (or of a plain task), nil when there is none.
func (f *Fleet) openMerge(project, item, task string) (*ledger.Merge, error) {
	ms, err := f.db.Merges(project, true)
	if err != nil {
		return nil, err
	}
	for i := range ms {
		if (item != "" && ms[i].Item == item) || (item == "" && ms[i].Task == task) {
			return &ms[i], nil
		}
	}
	return nil, nil
}

// RequestMerge queues a task's branch and starts its gates (Queue), or merges it once every gate is green.
func (f *Fleet) RequestMerge(ctx context.Context, r fleetapi.MergeRequest, now time.Time) (*fleetapi.Merge, error) {
	if !f.cfg.Projects.On() {
		return nil, fmt.Errorf("%w: projects are off in this fleetd", ErrRefused)
	}
	p, pt, ft, err := f.mergeTarget(r.Project, r.Task)
	if err != nil {
		return nil, err
	}
	mu := f.projLock(p.ID)
	mu.Lock()
	defer mu.Unlock()
	item := ""
	if pt != nil {
		item = pt.ID
	}
	m, err := f.openMerge(p.ID, item, ft.ID)
	if err != nil {
		return nil, err
	}
	switch {
	case r.Queue && m == nil:
		m, err = f.queueMerge(ctx, p, pt, ft, r.From, now)
	case r.Queue:
		err = f.requeue(ctx, p, m, now)
	case m == nil:
		return nil, fmt.Errorf("%w: %s is not in the merge queue: fleetctl merge %s --queue", ErrConflict, r.Task, r.Task)
	default:
		err = f.runMerge(ctx, p, m, now)
	}
	if m != nil {
		if cur, gerr := f.db.GetMerge(m.ID); gerr == nil {
			out := apiMerge(*cur)
			return &out, err
		}
	}
	return nil, err
}

// queueMerge adds a task's branch to the queue and starts its gates.
func (f *Fleet) queueMerge(ctx context.Context, p *ledger.Project, pt *ledger.PlanTask, ft *ledger.Task, by string, now time.Time) (*ledger.Merge, error) {
	if ft.Branch == "" {
		return nil, fmt.Errorf("%w: task %s reported no branch", ErrConflict, ft.ID)
	}
	if !ft.Closed.IsZero() && ft.Outcome != "done" {
		return nil, fmt.Errorf("%w: task %s ended %s, not done", ErrConflict, ft.ID, ft.Outcome)
	}
	if err := f.syncBack(ctx, ft); err != nil {
		return nil, fmt.Errorf("sync %s back: %w", ft.Branch, err)
	}
	dir := f.repoDir(p.Repo)
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	remote := f.fetch(gctx, dir)
	head, err := f.branchHead(gctx, dir, remote, ft.Branch)
	if err != nil {
		return nil, fmt.Errorf("%w: branch %s: %v", ErrBadInput, ft.Branch, err)
	}
	m := ledger.Merge{Project: p.ID, Task: ft.ID, Repo: p.Repo, Branch: ft.Branch, Base: p.Base, Head: head, RequestedBy: by, At: now}
	if pt != nil {
		m.Item = pt.ID
	}
	if m.Risky, err = f.riskyPaths(gctx, p, dir, remote, head); err != nil {
		return nil, err
	}
	if m.ID, err = f.db.AddMerge(m); err != nil {
		return nil, err
	}
	f.event(by, "fleet.merge.queued", "", map[string]any{"merge": m.ID, "project": p.ID, "task": ft.ID, "branch": ft.Branch, "head": head})
	if pt != nil && pt.State == ledger.PlanReview {
		f.casPlan(pt, ledger.PlanTaskUpdate{State: ptr(ledger.PlanQueued)}, now)
	}
	f.startGates(ctx, p, &m, now)
	f.settleMerge(ctx, p, m.ID, now)
	return &m, nil
}

// requeue runs again the gates that failed, on the same commit.
func (f *Fleet) requeue(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) error {
	if m.State == ledger.MergeRunning {
		return fmt.Errorf("%w: merge %d is running", ErrConflict, m.ID)
	}
	if m.Review == ledger.GateFailed {
		f.startReview(ctx, p, m, now)
	}
	if m.CI == ledger.GateFailed {
		f.startChecks(ctx, p, m, m.Head, now)
	}
	if m.Approval != 0 {
		if a, err := f.db.GetApproval(m.Approval); err == nil && (a.State == ledger.Denied || a.State == ledger.Expired) {
			f.askApproval(ctx, p, m, now)
		}
	}
	f.settleMerge(ctx, p, m.ID, now)
	return nil
}

// startGates starts every gate of a merge on its head: the review, the checks and, for risky paths, the operator's approval.
func (f *Fleet) startGates(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) {
	if f.cfg.Merge.Reviews() {
		f.startReview(ctx, p, m, now)
	} else {
		f.setMerge(m, ledger.MergeUpdate{Review: ptr(ledger.GateSkipped)}, now)
	}
	f.startChecks(ctx, p, m, m.Head, now)
	if len(m.Risky) > 0 {
		f.askApproval(ctx, p, m, now)
	} else if m.Approval != 0 {
		f.setMerge(m, ledger.MergeUpdate{Approval: ptr(int64(0))}, now)
	}
}

func (f *Fleet) setMerge(m *ledger.Merge, u ledger.MergeUpdate, now time.Time) {
	if err := f.db.UpdateMerge(m.ID, u, now); err != nil {
		f.Log("ledger: merge %d: %v", m.ID, err)
		return
	}
	if cur, err := f.db.GetMerge(m.ID); err == nil {
		*m = *cur
	}
}

// startReview hands the branch to a reviewer; with no agent free it stays pending and the tick tries again.
func (f *Fleet) startReview(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) {
	f.setMerge(m, ledger.MergeUpdate{Review: ptr(ledger.GatePending), ReviewTask: ptr(""), ReviewNote: ptr("")}, now)
	brief := fmt.Sprintf("Review for the merge queue of project %s: branch %s of repo %s, commit %s, against %s. "+
		"Read the change (git diff %s...%s) and judge whether it is correct, tested and fit to merge. Do not change the branch.\n\n"+
		"End your report with one line, exactly one of:\nVERDICT: pass\nVERDICT: changes <what must change, in one line>",
		p.ID, m.Branch, m.Repo, short(m.Head), m.Base, m.Base, m.Head)
	if m.Item != "" {
		brief = fmt.Sprintf("Plan task %s. ", m.Item) + brief
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	defer cancel()
	rep, err := f.Run(rctx, RunRequest{Brief: brief, Repo: m.Repo, From: leadOf(*p), Model: f.cfg.Merge.ReviewModel,
		Task: TaskID("review "+p.ID+" "+m.Branch, now)}, now)
	if err != nil {
		var nf *NoFreeAgent
		if !errors.As(err, &nf) {
			f.Log("merge %d: reviewer: %v", m.ID, err)
		}
		return
	}
	f.setMerge(m, ledger.MergeUpdate{ReviewTask: &rep.Task}, now)
	f.event(rep.Agent, "fleet.merge.review", "", map[string]any{"merge": m.ID, "task": rep.Task})
}

// startChecks runs the plan's checks as jobs on commit, from a worktree of fleetd's own; no checks skip the gate.
func (f *Fleet) startChecks(ctx context.Context, p *ledger.Project, m *ledger.Merge, commit string, now time.Time) {
	f.cancelChecks(m, now)
	set, err := plan.ReadSettings(p.Settings)
	if err != nil {
		f.Log("project %s: settings: %v", p.ID, err)
	}
	if len(set.Checks) == 0 {
		f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GateSkipped), CIJob: ptr(""), Checked: &commit}, now)
		return
	}
	fail := func(why string) {
		f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GateFailed), CIJob: ptr(""), Checked: &commit, Error: &why}, now)
	}
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	wt, err := f.mergeTree(gctx, m, commit)
	if err != nil {
		fail("checks: " + err.Error())
		return
	}
	var ids []string
	for _, c := range set.Checks {
		j, err := f.submitFleetdJob(fleetapi.JobRequest{Kind: ledger.JobCheck, Cmd: c.Run, Repo: m.Repo, Dir: wt, CPU: c.CPU, MemGB: c.MemGB,
			DiskGB: c.DiskGB, TimeoutS: int64(c.Timeout / time.Second)}, m.Task, p.ID, now)
		if err != nil {
			f.setMerge(m, ledger.MergeUpdate{CIJob: ptr(strings.Join(ids, ","))}, now)
			f.cancelChecks(m, now)
			fail(fmt.Sprintf("check %s: %v", c.Name, err))
			return
		}
		ids = append(ids, j.ID)
	}
	f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GatePending), CIJob: ptr(strings.Join(ids, ",")), Checked: &commit, Error: ptr("")}, now)
}

// cancelChecks stops a merge's check jobs that have not ended.
func (f *Fleet) cancelChecks(m *ledger.Merge, now time.Time) {
	for _, id := range jobIDs(m.CIJob) {
		if j, err := f.db.GetJob(id); err == nil && !j.Done() {
			if err := f.CancelJob(context.Background(), id, fleetdAgent, now); err != nil {
				f.Log("merge %d: cancel %s: %v", m.ID, id, err)
			}
		}
	}
}

func jobIDs(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// askApproval files the operator's approval for a merge that touches risky paths: plan or spec when it changes those.
func (f *Fleet) askApproval(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) {
	if m.Approval != 0 {
		if a, err := f.db.GetApproval(m.Approval); err == nil && a.State == ledger.Pending {
			_, _ = f.db.MoveApproval(a.ID, ledger.Pending, ledger.Expired, "fleetd", "a newer commit asks again", now)
		}
	}
	kind := ledger.ApprovalMerge
	set, _ := plan.ReadSettings(p.Settings)
	specs := firstNonEmpty(set.Specs, f.cfg.Projects.SpecsDir)
	for _, r := range m.Risky {
		switch {
		case r == p.PlanPath:
			kind = ledger.ApprovalPlan
		case kind == ledger.ApprovalMerge && specs != "" && strings.HasPrefix(r, strings.TrimSuffix(specs, "/")+"/"):
			kind = ledger.ApprovalSpec
		}
	}
	args, _ := json.Marshal(map[string]any{"merge": m.ID, "branch": m.Branch, "base": m.Base, "head": m.Head, "paths": m.Risky})
	what := map[string]string{ledger.ApprovalMerge: "touches risky paths", ledger.ApprovalPlan: "changes the plan", ledger.ApprovalSpec: "changes the specs"}[kind]
	title := fmt.Sprintf("Merge %s into %s (project %s): it %s", m.Branch, m.Base, p.ID, what)
	body := fmt.Sprintf("Merge %d, commit %s, task %s. Paths: %s.", m.ID, short(m.Head), firstNonEmpty(m.Item, m.Task), clip(strings.Join(m.Risky, ", "), 1500))
	a, err := f.fileProjectApproval(ctx, ledger.Approval{Agent: leadOf(*p), Task: m.Task, Tool: "merge", Args: args, Reason: title,
		Kind: kind, Project: p.ID, Ref: strconv.FormatInt(m.ID, 10)}, title, body, now)
	if err != nil {
		f.Log("merge %d: approval: %v", m.ID, err)
		return
	}
	f.setMerge(m, ledger.MergeUpdate{Approval: &a.ID}, now)
}

// approvalGate reacts at once to a decision on a project approval that guards a merge.
func (f *Fleet) approvalGate(a ledger.Approval, now time.Time) {
	if a.Project == "" || !slices.Contains([]string{ledger.ApprovalMerge, ledger.ApprovalPlan, ledger.ApprovalSpec}, a.Kind) {
		return
	}
	id, err := strconv.ParseInt(a.Ref, 10, 64)
	if err != nil {
		return
	}
	if m, err := f.db.GetMerge(id); err != nil || m.Approval != a.ID {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f.advanceMerges(ctx, a.Project, now)
}

// tickMerges moves every active project's merges: gates that answered, new commits, rechecks after a rebase.
func (f *Fleet) tickMerges(ctx context.Context, now time.Time) {
	f.expire(now)
	ps, err := f.db.Projects(false)
	if err != nil {
		f.Log("ledger: projects: %v", err)
		return
	}
	for _, p := range ps {
		if p.State == ledger.ProjectActive {
			f.advanceMerges(ctx, p.ID, now)
		}
	}
}

// advanceMerges moves one project's open merges, under its lock.
func (f *Fleet) advanceMerges(ctx context.Context, project string, now time.Time) {
	mu := f.projLock(project)
	mu.Lock()
	defer mu.Unlock()
	p, err := f.db.Project(project)
	if err != nil {
		return
	}
	ms, err := f.db.Merges(project, true)
	if err != nil {
		f.Log("ledger: merges %s: %v", project, err)
		return
	}
	for i := range ms {
		m := &ms[i]
		if m.State == ledger.MergeRunning {
			f.recheckDone(ctx, p, m, now)
			continue
		}
		f.newCommits(ctx, p, m, now)
		if m.Review == ledger.GatePending && m.ReviewTask == "" && f.cfg.Merge.Reviews() {
			f.startReview(ctx, p, m, now) // nobody was free when it was queued
		}
		f.settleMerge(ctx, p, m.ID, now)
	}
}

// newCommits re-runs a merge's gates once its branch has a new head and nobody works on it any more.
func (f *Fleet) newCommits(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) {
	task, branch := m.Task, m.Branch
	if m.Item != "" {
		pt, err := f.planTask(p.ID, m.Item)
		if err != nil || pt.Task == "" {
			return
		}
		if pt.State != ledger.PlanReview && pt.State != ledger.PlanQueued {
			return // being worked on again: its gates run when it reports
		}
		task = pt.Task
	}
	ft, err := f.db.Task(task)
	if err != nil || ft.Closed.IsZero() {
		return // still being worked on
	}
	branch = firstNonEmpty(ft.Branch, branch)
	dir := f.repoDir(m.Repo)
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	head, err := f.branchHead(gctx, dir, "", branch)
	if err != nil && task != m.Task { // a new run on a host of its own: bring its branch back first
		if err = f.syncBack(ctx, ft); err == nil {
			head, err = f.branchHead(gctx, dir, f.fetch(gctx, dir), branch)
		}
	}
	if err != nil || (head == m.Head && task == m.Task) {
		return
	}
	risky, err := f.riskyPaths(gctx, p, dir, "", head)
	if err != nil {
		f.Log("merge %d: %v", m.ID, err)
		return
	}
	f.cancelChecks(m, now)
	f.setMerge(m, ledger.MergeUpdate{Task: &task, Branch: &branch, Head: &head, Risky: &risky, State: ptr(ledger.MergeWaiting), Error: ptr("")}, now)
	if m.Item != "" {
		if pt, err := f.planTask(p.ID, m.Item); err == nil && pt.State == ledger.PlanReview {
			f.casPlan(pt, ledger.PlanTaskUpdate{State: ptr(ledger.PlanQueued)}, now)
		}
	}
	f.event(ft.Agent, "fleet.merge.commit", "", map[string]any{"merge": m.ID, "head": head})
	f.startGates(ctx, p, m, now)
}

func (f *Fleet) planTask(project, id string) (*ledger.PlanTask, error) {
	pts, err := f.db.PlanTasks(project, "")
	if err != nil {
		return nil, err
	}
	for i := range pts {
		if pts[i].ID == id {
			return &pts[i], nil
		}
	}
	return nil, ledger.ErrNoPlanTask
}

// gates reads a merge's gates as they stand: review, CI and approval, each pending, passed (or skipped) or failed with why.
type gates struct {
	pending       bool
	failed, owner string // what failed, and whose it is to fix: "agent" or "lead"
}

func (f *Fleet) readGates(m *ledger.Merge, now time.Time) gates {
	var g gates
	fail := func(why, owner string) {
		if g.failed == "" {
			g.failed, g.owner = why, owner
		}
	}
	switch m.Review {
	case ledger.GatePending:
		if m.ReviewTask == "" {
			g.pending = true
			break
		}
		verdict, note, ended := f.verdict(m.ReviewTask)
		switch {
		case verdict == "pass":
			f.setMerge(m, ledger.MergeUpdate{Review: ptr(ledger.GatePassed), ReviewNote: &note}, now)
		case verdict == "changes":
			f.setMerge(m, ledger.MergeUpdate{Review: ptr(ledger.GateFailed), ReviewNote: &note}, now)
			fail("the reviewer asks for changes: "+note, "agent")
		case ended:
			note = "reviewer task " + m.ReviewTask + " ended without a VERDICT line"
			f.setMerge(m, ledger.MergeUpdate{Review: ptr(ledger.GateFailed), ReviewNote: &note}, now)
			fail(note, "lead")
		default:
			g.pending = true
		}
	case ledger.GateFailed:
		if strings.Contains(m.ReviewNote, "without a VERDICT") {
			fail(m.ReviewNote, "lead")
		} else {
			fail("the reviewer asks for changes: "+m.ReviewNote, "agent")
		}
	}
	switch m.CI {
	case ledger.GatePending:
		ci, why := f.checksState(m)
		switch ci {
		case ledger.GatePassed:
			f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GatePassed)}, now)
		case ledger.GateFailed:
			f.cancelChecks(m, now)
			f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GateFailed), Error: &why}, now)
			fail(why, "agent")
		default:
			g.pending = true
		}
	case ledger.GateFailed:
		fail(firstNonEmpty(m.Error, "a check failed"), "agent")
	}
	if m.Approval != 0 {
		a, err := f.db.GetApproval(m.Approval)
		switch {
		case err != nil || a.State == ledger.Pending:
			g.pending = true
		case a.State == ledger.Denied:
			fail(fmt.Sprintf("%s denied approval %d: %s", a.DecidedBy, a.ID, firstNonEmpty(a.Note, "no reason given")), "agent")
		case a.State == ledger.Expired:
			fail(fmt.Sprintf("approval %d expired with no decision; queue it again to ask again", a.ID), "lead")
		}
	}
	return g
}

// verdict reads a reviewer's verdict from its reports; ended says its task closed without one.
func (f *Fleet) verdict(task string) (verdict, note string, ended bool) {
	rs, err := f.db.TaskReports(task, 0)
	if err != nil {
		return "", "", false
	}
	for i := len(rs) - 1; i >= 0; i-- {
		if ms := verdictLine.FindAllStringSubmatch(rs[i].Text, -1); len(ms) > 0 {
			last := ms[len(ms)-1]
			return strings.ToLower(last[1]), strings.TrimSpace(last[2]), true
		}
	}
	t, err := f.db.Task(task)
	return "", "", err == nil && !t.Closed.IsZero()
}

// checksState is the CI gate from its jobs: passed when every one exited 0, failed at the first that did not.
func (f *Fleet) checksState(m *ledger.Merge) (string, string) {
	ids := jobIDs(m.CIJob)
	if len(ids) == 0 {
		return ledger.GatePending, ""
	}
	state := ledger.GatePassed
	for _, id := range ids {
		j, err := f.db.GetJob(id)
		if err != nil {
			return ledger.GateFailed, fmt.Sprintf("check job %s: %v", id, err)
		}
		switch {
		case !j.Done():
			state = ledger.GatePending
		case j.State != ledger.JobDone || j.ExitCode == nil || *j.ExitCode != 0:
			why := firstNonEmpty(j.Error, j.State)
			return ledger.GateFailed, fmt.Sprintf("check %q failed on %s (%s); its log: fleetctl job log %s", j.Cmd, short(m.Checked), why, j.ID)
		}
	}
	return state, ""
}

// settleMerge sets a merge's state from its gates: ready when all are green, and sends a failure back once.
func (f *Fleet) settleMerge(ctx context.Context, p *ledger.Project, id int64, now time.Time) {
	m, err := f.db.GetMerge(id)
	if err != nil || (m.State != ledger.MergeWaiting && m.State != ledger.MergeReady) {
		return
	}
	g := f.readGates(m, now)
	state := ledger.MergeWaiting
	if !g.pending && g.failed == "" {
		state = ledger.MergeReady
	}
	if state != m.State {
		if ok, err := f.db.UpdateMergeIf(m.ID, m.State, ledger.MergeUpdate{State: &state}, now); err != nil || !ok {
			return
		}
	}
	if state == ledger.MergeReady {
		f.tellLeadOnce(ctx, *p, fmt.Sprintf("merge:%d:ready:%s", m.ID, m.Head), fmt.Sprintf("merge %d (%s, branch %s) is ready: every gate is green. Merge it with fleetctl merge %s --project %s.",
			m.ID, firstNonEmpty(m.Item, m.Task), m.Branch, firstNonEmpty(m.Item, m.Task), p.ID), now)
		return
	}
	if g.failed == "" {
		return
	}
	key := fmt.Sprintf("merge:%d:failed:%s:%s:%s:%d", m.ID, m.Head, m.ReviewTask, m.CIJob, m.Approval)
	if first, err := f.db.Told(p.ID, key, now); err != nil || !first {
		return
	}
	f.tellLead(ctx, *p, fmt.Sprintf("merge %d (%s, branch %s) is held: %s", m.ID, firstNonEmpty(m.Item, m.Task), m.Branch, g.failed), now)
	if g.owner == "agent" {
		f.sendBack(ctx, p, m, g.failed, now)
	}
}

// sendBack hands a failed gate to the task's agent: a follow-up while its task is open, else the plan task runs again with it.
func (f *Fleet) sendBack(ctx context.Context, p *ledger.Project, m *ledger.Merge, why string, now time.Time) {
	text := fmt.Sprintf("The merge gate sent branch %s back (merge %d, commit %s): %s\nFix it with new commits on the same branch, then report again; the gates run again on the new commit.",
		m.Branch, m.ID, short(m.Head), why)
	if t, err := f.openTask(m.Task); err == nil {
		if err := f.Followup(ctx, t.ID, leadOf(*p), text, now); err != nil {
			f.Log("merge %d: follow-up to %s: %v", m.ID, t.ID, err)
		}
		return
	}
	if m.Item == "" {
		return // a plain task: the lead was told and decides
	}
	pt, err := f.planTask(p.ID, m.Item)
	if err != nil || (pt.State != ledger.PlanQueued && pt.State != ledger.PlanReview) {
		return
	}
	err = f.dispatch(ctx, *p, pt, text, now)
	if err == nil {
		return
	}
	// Nobody free now: it waits as ready, with the failure as its handoff.
	if !f.casPlan(pt, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady), Task: ptr(""), Handoff: &text, Note: ptr("sent back by merge " + strconv.FormatInt(m.ID, 10))}, now) {
		f.Log("merge %d: send %s back: %v", m.ID, pt.ID, err)
	}
}

// runMerge merges a ready merge: rebase (or merge) onto the base in a worktree of fleetd's own, re-check if the base
// moved, then fast-forward the base and push. One merge of a repo at a time.
func (f *Fleet) runMerge(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) error {
	f.settleMerge(ctx, p, m.ID, now)
	cur, err := f.db.GetMerge(m.ID)
	if err != nil {
		return err
	}
	if cur.State != ledger.MergeReady {
		g := f.readGates(cur, now)
		why := "a gate is pending: " + f.gateSummary(cur)
		if g.failed != "" {
			why = g.failed
		}
		if cur.State == ledger.MergeRunning {
			why = "it is running already"
		}
		return fmt.Errorf("%w: merge %d is %s: %s", ErrConflict, cur.ID, cur.State, why)
	}
	rl := f.repoLock(cur.Repo)
	if !rl.TryLock() {
		return fmt.Errorf("%w: another merge of %s is running", ErrConflict, cur.Repo)
	}
	defer rl.Unlock()
	if others, _ := f.db.Merges("", true); slices.ContainsFunc(others, func(o ledger.Merge) bool {
		return o.ID != cur.ID && o.Repo == cur.Repo && o.State == ledger.MergeRunning
	}) {
		return fmt.Errorf("%w: another merge of %s is running", ErrConflict, cur.Repo)
	}
	if ok, err := f.db.UpdateMergeIf(cur.ID, ledger.MergeReady, ledger.MergeUpdate{State: ptr(ledger.MergeRunning), Error: ptr("")}, now); err != nil || !ok {
		return fmt.Errorf("%w: merge %d moved meanwhile", ErrConflict, cur.ID)
	}
	*m = *cur
	m.State = ledger.MergeRunning
	ft, _ := f.db.Task(m.Task)
	if ft != nil {
		if err := f.syncBack(ctx, ft); err != nil {
			f.backToReady(m, "sync back: "+err.Error(), now)
			return err
		}
	}
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	result, err := f.combine(gctx, p, m)
	if errors.Is(err, errMergeConflict) {
		f.failMerge(ctx, p, m, err.Error(), now)
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	if err != nil {
		f.backToReady(m, err.Error(), now)
		return err
	}
	if !f.sameTree(gctx, f.repoDir(m.Repo), result, m.Checked) {
		set, _ := plan.ReadSettings(p.Settings)
		if len(set.Checks) > 0 {
			f.startChecks(ctx, p, m, result, now)
			f.event(m.RequestedBy, "fleet.merge.recheck", "", map[string]any{"merge": m.ID, "commit": result})
			return nil // the tick finishes it when the checks pass (recheckDone)
		}
		f.setMerge(m, ledger.MergeUpdate{Checked: &result}, now)
	}
	return f.finishMerge(gctx, p, m, result, now)
}

// gateSummary says each gate's state, for a refusal.
func (f *Fleet) gateSummary(m *ledger.Merge) string {
	s := fmt.Sprintf("review %s, ci %s", m.Review, m.CI)
	if m.Approval != 0 {
		if a, err := f.db.GetApproval(m.Approval); err == nil {
			s += fmt.Sprintf(", approval %d %s", a.ID, a.State)
		}
	}
	return s
}

// recheckDone finishes a running merge whose checks on the rebased commit have answered.
func (f *Fleet) recheckDone(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) {
	ci, why := m.CI, ""
	if ci == ledger.GatePending {
		ci, why = f.checksState(m)
	}
	switch ci {
	case ledger.GatePending:
		return
	case ledger.GateFailed:
		f.cancelChecks(m, now)
		f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GateFailed), Error: &why}, now)
		f.backToReady(m, why, now) // settleMerge holds it waiting with the failed check, and sends it back
		f.settleMerge(ctx, p, m.ID, now)
		return
	}
	f.setMerge(m, ledger.MergeUpdate{CI: ptr(ledger.GatePassed)}, now)
	rl := f.repoLock(m.Repo)
	if !rl.TryLock() {
		return
	}
	defer rl.Unlock()
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	// The base may have moved again while the checks ran: combine again, and check again if the result changed.
	result, err := f.combine(gctx, p, m)
	switch {
	case errors.Is(err, errMergeConflict):
		f.failMerge(ctx, p, m, err.Error(), now)
	case err != nil:
		f.backToReady(m, err.Error(), now)
	case !f.sameTree(gctx, f.repoDir(m.Repo), result, m.Checked):
		f.startChecks(ctx, p, m, result, now)
	default:
		if err := f.finishMerge(gctx, p, m, result, now); err != nil {
			f.tellLead(ctx, *p, fmt.Sprintf("merge %d (%s): %v", m.ID, m.Branch, err), now)
		}
	}
}

// backToReady leaves a merge that could not finish for the lead to try again, or for settleMerge to hold.
func (f *Fleet) backToReady(m *ledger.Merge, why string, now time.Time) {
	if _, err := f.db.UpdateMergeIf(m.ID, ledger.MergeRunning, ledger.MergeUpdate{State: ptr(ledger.MergeReady), Error: &why}, now); err != nil {
		f.Log("ledger: merge %d: %v", m.ID, err)
	}
	f.removeTrees(m)
}

// failMerge ends a merge that cannot go in as it is, and tells the agent and the lead.
func (f *Fleet) failMerge(ctx context.Context, p *ledger.Project, m *ledger.Merge, why string, now time.Time) {
	f.cancelChecks(m, now)
	if ok, err := f.db.UpdateMergeIf(m.ID, ledger.MergeRunning, ledger.MergeUpdate{State: ptr(ledger.MergeFailed), Error: &why}, now); err != nil || !ok {
		return
	}
	m.State, m.Error = ledger.MergeFailed, why
	f.removeTrees(m)
	f.event(m.RequestedBy, "fleet.merge.failed", "", map[string]any{"merge": m.ID, "error": clip(why, 300)})
	f.tellLead(ctx, *p, fmt.Sprintf("merge %d (%s, branch %s) failed: %s", m.ID, firstNonEmpty(m.Item, m.Task), m.Branch, why), now)
	f.sendBack(ctx, p, m, why+". Rebase the branch onto "+m.Base+", resolve the conflict, and report again; the lead queues it anew.", now)
}

var errMergeConflict = errors.New("conflict")

// combine puts the branch's head onto the current base in a fresh worktree: a rebase (ff) or a merge commit (merge).
// It returns the commit that becomes the base.
func (f *Fleet) combine(ctx context.Context, p *ledger.Project, m *ledger.Merge) (string, error) {
	dir := f.repoDir(m.Repo)
	remote := f.fetch(ctx, dir)
	base, err := f.baseHead(ctx, dir, remote, m.Base)
	if err != nil {
		return "", fmt.Errorf("base %s: %w", m.Base, err)
	}
	wt := filepath.Join(f.mergesDir(), fmt.Sprintf("%d-combine", m.ID))
	f.dropTree(ctx, dir, wt)
	defer f.dropTree(context.WithoutCancel(ctx), dir, wt)
	id := []string{"-c", "user.name=fleetd", "-c", "user.email=fleetd@localhost"}
	if f.cfg.Merge.Strategy == "merge" {
		if _, err := f.git(ctx, dir, "worktree", "add", "--detach", "--force", wt, base); err != nil {
			return "", err
		}
		if _, err := f.git(ctx, wt, append(id, "merge", "--no-ff", "--no-edit", "-m", fmt.Sprintf("Merge branch '%s' into %s", m.Branch, m.Base), m.Head)...); err != nil {
			files := f.conflicts(ctx, wt)
			_, _ = f.git(ctx, wt, "merge", "--abort")
			return "", fmt.Errorf("%w: %s does not merge cleanly onto %s at %s%s", errMergeConflict, m.Branch, m.Base, short(base), files)
		}
	} else {
		if _, err := f.git(ctx, dir, "worktree", "add", "--detach", "--force", wt, m.Head); err != nil {
			return "", err
		}
		if _, err := f.git(ctx, wt, append(id, "rebase", base)...); err != nil {
			files := f.conflicts(ctx, wt)
			_, _ = f.git(ctx, wt, "rebase", "--abort")
			return "", fmt.Errorf("%w: %s does not rebase cleanly onto %s at %s%s", errMergeConflict, m.Branch, m.Base, short(base), files)
		}
	}
	out, err := f.git(ctx, wt, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	result := strings.TrimSpace(out)
	// A ref keeps the commit from gc while its checks run.
	if _, err := f.git(ctx, dir, "update-ref", mergeRef(m.ID), result); err != nil {
		return "", err
	}
	return result, nil
}

// conflicts names the files a stopped rebase or merge left in conflict, for the agent who resolves them.
func (f *Fleet) conflicts(ctx context.Context, wt string) string {
	out, err := f.git(ctx, wt, "diff", "--name-only", "--diff-filter=U")
	if err != nil || strings.TrimSpace(out) == "" {
		return ""
	}
	return ": conflict in " + strings.Join(strings.Fields(out), ", ")
}

func mergeRef(id int64) string { return fmt.Sprintf("refs/fleet/merge/%d", id) }

// finishMerge fast-forwards the base to result, pushes it, and releases what waited on the task.
func (f *Fleet) finishMerge(ctx context.Context, p *ledger.Project, m *ledger.Merge, result string, now time.Time) error {
	dir := f.repoDir(m.Repo)
	if remote := f.pushRemote(ctx, dir); remote != "" {
		if _, err := f.git(ctx, dir, "push", "--porcelain", remote, result+":refs/heads/"+m.Base); err != nil {
			why := fmt.Sprintf("push to %s: %v", remote, err)
			f.backToReady(m, why, now)
			return errors.New(why)
		}
	}
	if err := f.advanceBase(ctx, dir, m.Base, result); err != nil {
		if f.pushRemote(ctx, dir) == "" {
			why := "fast-forward " + m.Base + ": " + err.Error()
			f.backToReady(m, why, now)
			return errors.New(why)
		}
		f.Log("merge %d: local %s not moved (pushed already): %v", m.ID, m.Base, err)
	}
	if ok, err := f.db.UpdateMergeIf(m.ID, ledger.MergeRunning, ledger.MergeUpdate{State: ptr(ledger.MergeMerged), MergeCommit: &result, Merged: &now, Error: ptr("")}, now); err != nil || !ok {
		return fmt.Errorf("merge %d moved while it merged", m.ID)
	}
	m.State, m.MergeCommit = ledger.MergeMerged, result
	f.removeTrees(m)
	_, _ = f.git(ctx, dir, "update-ref", "-d", mergeRef(m.ID))
	f.merged(ctx, p, m, now)
	return nil
}

// merged marks the plan task merged, releases its links, completes its milestone when it was the last, closes the
// task as merged and tells the lead.
func (f *Fleet) merged(ctx context.Context, p *ledger.Project, m *ledger.Merge, now time.Time) {
	f.event(m.RequestedBy, "fleet.merge.merged", "", map[string]any{"merge": m.ID, "project": p.ID, "commit": m.MergeCommit})
	if err := f.db.CloseTask(m.Task, now, "merged", m.Branch, ""); err != nil {
		f.Log("ledger: close %s merged: %v", m.Task, err)
	}
	released := ""
	if m.Item != "" {
		if err := f.db.UpdatePlanTask(p.ID, m.Item, ledger.PlanTaskUpdate{State: ptr(ledger.PlanMerged), Note: ptr("")}, now); err != nil {
			f.Log("ledger: plan task %s/%s merged: %v", p.ID, m.Item, err)
		}
		ls, err := f.db.ResolveLinks(p.ID, m.Item, now)
		if err != nil {
			f.Log("ledger: links to %s/%s: %v", p.ID, m.Item, err)
		}
		var names []string
		for _, l := range ls {
			names = append(names, l.Src)
		}
		if len(names) > 0 {
			released = "; released " + strings.Join(names, ", ")
		}
		f.milestoneDone(p.ID, m.Item, now)
	}
	f.tellLead(ctx, *p, fmt.Sprintf("merge %d (%s, branch %s) merged into %s at %s%s.", m.ID, firstNonEmpty(m.Item, m.Task), m.Branch, m.Base, short(m.MergeCommit), released), now)
}

// milestoneDone completes a plan task's milestone once every task of it merged (cancelled ones aside).
func (f *Fleet) milestoneDone(project, item string, now time.Time) {
	pt, err := f.planTask(project, item)
	if err != nil {
		return
	}
	ts, err := f.db.PlanTasks(project, pt.Milestone)
	if err != nil {
		return
	}
	for _, t := range ts {
		if t.State != ledger.PlanMerged && t.State != ledger.PlanCancelled {
			return
		}
	}
	if err := f.db.SetMilestoneState(project, pt.Milestone, ledger.MilestoneDone, now); err != nil {
		f.Log("ledger: milestone %s/%s: %v", project, pt.Milestone, err)
	}
}

// advanceBase moves the local base to result: where it is checked out, by a fast-forward of that worktree; else its ref, only forward.
func (f *Fleet) advanceBase(ctx context.Context, dir, base, result string) error {
	out, err := f.git(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	wt := ""
	for _, block := range strings.Split(out, "\n\n") {
		var path string
		for _, line := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				path = p
			}
			if line == "branch refs/heads/"+base {
				wt = path
			}
		}
	}
	if wt != "" {
		_, err := f.git(ctx, wt, "merge", "--ff-only", "--quiet", result)
		return err
	}
	old, err := f.git(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+base)
	if err != nil {
		_, err = f.git(ctx, dir, "update-ref", "refs/heads/"+base, result)
		return err
	}
	old = strings.TrimSpace(old)
	if _, err := f.git(ctx, dir, "merge-base", "--is-ancestor", old, result); err != nil {
		return fmt.Errorf("local %s at %s is not behind %s", base, short(old), short(result))
	}
	_, err = f.git(ctx, dir, "update-ref", "refs/heads/"+base, result, old)
	return err
}

func (f *Fleet) repoDir(repo string) string { return filepath.Join(f.cfg.Code, repo) }

func (f *Fleet) mergesDir() string { return filepath.Join(f.cfg.StateDir, "merges") }

// mergeTree is a worktree of fleetd's own at commit, for that commit's checks; one per commit, as a queued job ships it later.
func (f *Fleet) mergeTree(ctx context.Context, m *ledger.Merge, commit string) (string, error) {
	wt := filepath.Join(f.mergesDir(), fmt.Sprintf("%d-%s", m.ID, short(commit)))
	if _, err := os.Stat(wt); err == nil {
		return wt, nil
	}
	if err := os.MkdirAll(f.mergesDir(), 0o700); err != nil {
		return "", err
	}
	if _, err := f.git(ctx, f.repoDir(m.Repo), "worktree", "add", "--detach", "--force", wt, commit); err != nil {
		return "", err
	}
	return wt, nil
}

// removeTrees removes a merge's worktrees once nothing will ship them.
func (f *Fleet) removeTrees(m *ledger.Merge) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ws, _ := filepath.Glob(filepath.Join(f.mergesDir(), fmt.Sprintf("%d-*", m.ID)))
	for _, wt := range ws {
		f.dropTree(ctx, f.repoDir(m.Repo), wt)
	}
}

func (f *Fleet) dropTree(ctx context.Context, dir, wt string) {
	if _, err := os.Stat(wt); err != nil {
		return
	}
	if _, err := f.git(ctx, dir, "worktree", "remove", "--force", wt); err != nil {
		_ = os.RemoveAll(wt)
		_, _ = f.git(ctx, dir, "worktree", "prune")
	}
}

// fetch brings the remote's branches into the canonical repo and returns the remote, "" when there is none.
func (f *Fleet) fetch(ctx context.Context, dir string) string {
	remote := f.pushRemote(ctx, dir)
	if remote == "" {
		return ""
	}
	if _, err := f.git(ctx, dir, "fetch", "--quiet", "--prune", remote); err != nil {
		f.Log("merge: fetch %s in %s: %v", remote, dir, err)
	}
	return remote
}

// pushRemote is merge.push_remote, or origin when unset and the repo has one.
func (f *Fleet) pushRemote(ctx context.Context, dir string) string {
	if r := f.cfg.Merge.PushRemote; r != nil {
		return *r
	}
	out, err := f.git(ctx, dir, "remote")
	if err != nil {
		return ""
	}
	if slices.Contains(strings.Fields(out), "origin") {
		return "origin"
	}
	return ""
}

// branchHead is a branch's commit: the canonical repo's, where agents' worktrees commit, else the remote's.
func (f *Fleet) branchHead(ctx context.Context, dir, remote, branch string) (string, error) {
	refs := []string{"refs/heads/" + branch}
	if remote != "" {
		refs = append(refs, "refs/remotes/"+remote+"/"+branch)
	}
	return f.refHead(ctx, dir, branch, refs)
}

// baseHead is the base's commit: the remote's, where a merge pushes, else the canonical repo's.
func (f *Fleet) baseHead(ctx context.Context, dir, remote, base string) (string, error) {
	refs := []string{"refs/heads/" + base}
	if remote != "" {
		refs = append([]string{"refs/remotes/" + remote + "/" + base}, refs...)
	}
	return f.refHead(ctx, dir, base, refs)
}

func (f *Fleet) refHead(ctx context.Context, dir, branch string, refs []string) (string, error) {
	if _, err := f.git(ctx, dir, "check-ref-format", "--branch", branch); err != nil {
		return "", fmt.Errorf("%q is not a branch name", branch)
	}
	for _, ref := range refs {
		if out, err := f.git(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil && strings.TrimSpace(out) != "" {
			return strings.TrimSpace(out), nil
		}
	}
	return "", fmt.Errorf("no branch %s in %s", branch, dir)
}

// sameTree says two commits hold the same files: checks that passed on one hold for the other.
func (f *Fleet) sameTree(ctx context.Context, dir, a, b string) bool {
	if a == b {
		return true
	}
	ta, err1 := f.git(ctx, dir, "rev-parse", "--verify", "--quiet", a+"^{tree}")
	tb, err2 := f.git(ctx, dir, "rev-parse", "--verify", "--quiet", b+"^{tree}")
	return err1 == nil && err2 == nil && strings.TrimSpace(ta) == strings.TrimSpace(tb)
}

// riskyPaths are the paths the branch changes since it left the base that match merge.risky, the plan's risky, the
// plan file or the specs.
func (f *Fleet) riskyPaths(ctx context.Context, p *ledger.Project, dir, remote, head string) ([]string, error) {
	base, err := f.baseHead(ctx, dir, remote, p.Base)
	if err != nil {
		return nil, fmt.Errorf("base %s: %w", p.Base, err)
	}
	out, err := f.git(ctx, dir, "diff", "--name-only", "--no-renames", base+"..."+head)
	if err != nil {
		return nil, err
	}
	set, _ := plan.ReadSettings(p.Settings)
	pats := append(append([]string{p.PlanPath}, f.cfg.Merge.Risky...), set.Risky...)
	if specs := strings.TrimSuffix(firstNonEmpty(set.Specs, f.cfg.Projects.SpecsDir), "/"); specs != "" {
		pats = append(pats, specs+"/**")
	}
	var risky []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		for _, pat := range pats {
			if pat != "" && globMatch(pat, line) {
				risky = append(risky, line)
				break
			}
		}
	}
	return risky, nil
}

// globMatch matches a slash path against a glob whose ** stands for any number of directories.
func globMatch(pattern, name string) bool {
	return globParts(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func globParts(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if globParts(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], name[0]); err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}
