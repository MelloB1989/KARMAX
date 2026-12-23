package fleetapi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// The fake's projects: "shop", three milestones mid-flight, for the project view's demo and goldens.

type fakeProjects struct {
	decided map[int64]string // approval id → approved | denied
	merged  map[string]bool  // plan task id → merge asked
}

func (f *Fake) projects() *fakeProjects {
	if f.proj == nil {
		f.proj = &fakeProjects{decided: map[int64]string{}, merged: map[string]bool{}}
	}
	return f.proj
}

func (f *Fake) shopTasks(now time.Time) []PlanTask {
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	return []PlanTask{
		{ID: "m1-schema", Milestone: "m1", Title: "Accounts schema and migrations", State: "merged", Task: "20261221-m1-schema-1a2b", Agent: "agent-02", Branch: "fleet/agent-02/m1-schema", Updated: ago(300)},
		{ID: "m1-api", Milestone: "m1", Title: "Accounts API", State: "merged", Task: "20261221-m1-api-3c4d", Agent: "agent-03", Branch: "fleet/agent-03/m1-api", Updated: ago(180)},
		{ID: "m1-web", Milestone: "m1", Title: "Sign-up and login pages", State: "queued", Task: "20261221-m1-web-5e6f", Agent: "agent-05", Branch: "fleet/agent-05/m1-web", Files: 14, Added: 612, Deleted: 40, Updated: ago(12)},
		{ID: "m2-cart", Milestone: "m2", Title: "Cart service", Brief: "docs/tasks/m2-cart.md", State: "working", Task: "20261221-m2-cart-7a8b", Agent: "agent-01", Branch: "fleet/agent-01/m2-cart", Files: 9, Added: 388, Deleted: 21, Messages: 4, Skills: []string{"go-service", "postgres"}, Updated: ago(3)},
		{ID: "m2-pricing", Milestone: "m2", Title: "Pricing rules engine", State: "review", Task: "20261221-m2-pricing-9c0d", Agent: "agent-07", Branch: "fleet/agent-07/m2-pricing", Files: 6, Added: 274, Deleted: 8, Updated: ago(7)},
		{ID: "m2-checkout", Milestone: "m2", Title: "Checkout flow", State: "blocked", Task: "20261221-m2-checkout-1e2f", Agent: "agent-06", Branch: "fleet/agent-06/m2-checkout", WaitsOn: []string{"m2-cart"}, Note: "needs the cart's reserve call", Files: 3, Added: 96, Messages: 3, Updated: ago(9)},
		{ID: "m2-email", Milestone: "m2", Title: "Order emails", State: "parked", Task: "20261221-m2-email-3a4b", Agent: "", WaitsOn: []string{"m2-pricing"}, Note: "stubbed totals; parked for the real ones", Updated: ago(25)},
		{ID: "m2-search", Milestone: "m2", Title: "Product search", Brief: "Search products by name and tag; results in under 100 ms for 50k products.", State: "ready", Updated: ago(40)},
		{ID: "m3-admin", Milestone: "m3", Title: "Admin dashboard", State: "planned", WaitsOn: []string{"m2-checkout"}, Updated: ago(600)},
		{ID: "m3-reports", Milestone: "m3", Title: "Sales reports", State: "planned", WaitsOn: []string{"m3-admin"}, Updated: ago(600)},
	}
}

func (f *Fake) shopSummary(now time.Time, tasks []PlanTask) ProjectSummary {
	s := ProjectSummary{ID: "shop", Repo: "shop", Base: "main", Lead: "lead-shop", LeadState: "idle", State: "active",
		PlanCommit: "4f1c2a9", Counts: map[string]int{}, Queue: 1, Approvals: 2, Jobs: 2, JobsQueued: 1, Updated: now.Add(-3 * time.Minute)}
	ms := []MilestoneSummary{{ID: "m1", Title: "Accounts", State: "active"}, {ID: "m2", Title: "Cart and checkout", State: "active"}, {ID: "m3", Title: "Back office", State: "planned"}}
	for _, t := range tasks {
		s.Counts[t.State]++
		switch t.State {
		case "blocked":
			s.Blocked++
		case "parked":
			s.Parked++
		}
		if t.Agent != "" && t.State != "merged" && !slices.Contains(s.Agents, t.Agent) {
			s.Agents = append(s.Agents, t.Agent)
		}
		for i := range ms {
			if ms[i].ID == t.Milestone {
				ms[i].Total++
				if t.State == "merged" {
					ms[i].Done++
				}
			}
		}
	}
	s.Milestones = ms
	return s
}

func (f *Fake) Projects(ctx context.Context) ([]ProjectSummary, error) {
	now := f.Now()
	tasks := f.shopTasks(now)
	docs := ProjectSummary{ID: "docs-site", Repo: "docs-site", Base: "main", Lead: "lead-docs-site", LeadState: "working", State: "active",
		Counts: map[string]int{"merged": 5, "working": 1, "ready": 2}, Jobs: 0,
		Milestones: []MilestoneSummary{{ID: "m1", Title: "Content migration", State: "active", Done: 5, Total: 8}},
		Agents:     []string{"agent-09"}, Updated: now.Add(-11 * time.Minute)}
	return []ProjectSummary{f.shopSummary(now, tasks), docs}, nil
}

func (f *Fake) Project(ctx context.Context, id string) (*ProjectDetail, error) {
	if id != "shop" && id != "docs-site" {
		return nil, fmt.Errorf("no such project %q", id)
	}
	now := f.Now()
	tasks := f.shopTasks(now)
	d := &ProjectDetail{
		Summary: f.shopSummary(now, tasks),
		Milestones: []Milestone{
			{ID: "m1", Ord: 1, Title: "Accounts", Goal: "Sign up, log in, reset a password", Contract: "docs/contracts/accounts.md", State: "active"},
			{ID: "m2", Ord: 2, Title: "Cart and checkout", Goal: "Buy something end to end", Contract: "docs/contracts/cart.md", State: "active"},
			{ID: "m3", Ord: 3, Title: "Back office", Goal: "Run the shop", State: "planned"},
		},
		Tasks: tasks,
		Links: []TaskLink{
			{ID: 1, Src: "m1-web", Dst: "m1-api", Kind: "depends_on", By: "plan", At: now.Add(-20 * time.Hour), Resolved: now.Add(-3 * time.Hour)},
			{ID: 2, Src: "m2-checkout", Dst: "m2-cart", Kind: "blocked_on", Reason: "needs the cart's reserve call", By: "agent-06", At: now.Add(-9 * time.Minute)},
			{ID: 3, Src: "m2-email", Dst: "m2-pricing", Kind: "blocked_on", Reason: "order totals", By: "agent-04", At: now.Add(-25 * time.Minute)},
			{ID: 4, Src: "m3-admin", Dst: "m2-checkout", Kind: "depends_on", By: "plan", At: now.Add(-20 * time.Hour)},
			{ID: 5, Src: "m3-reports", Dst: "m3-admin", Kind: "depends_on", By: "plan", At: now.Add(-20 * time.Hour)},
		},
	}
	d.Merges, _ = f.merges(now)
	if id == "docs-site" {
		d.Summary.ID, d.Summary.Repo, d.Summary.Lead = "docs-site", "docs-site", "lead-docs-site"
	}
	return d, nil
}

func (f *Fake) merges(now time.Time) ([]Merge, error) {
	ms := []Merge{
		{ID: 7, Project: "shop", Item: "m1-web", Task: "20261221-m1-web-5e6f", Repo: "shop", Branch: "fleet/agent-05/m1-web", Base: "main",
			State: "waiting", Review: "passed", ReviewNote: "clean; one nit on error copy", CI: "pending", CIJob: "j-0192", Risky: []string{"migrations/0007_sessions.sql"}, Approval: 41,
			At: now.Add(-12 * time.Minute), Updated: now.Add(-2 * time.Minute)},
		{ID: 8, Project: "shop", Item: "m2-pricing", Task: "20261221-m2-pricing-9c0d", Repo: "shop", Branch: "fleet/agent-07/m2-pricing", Base: "main",
			State: "waiting", Review: "pending", CI: "passed", CIJob: "j-0188", At: now.Add(-7 * time.Minute), Updated: now.Add(-5 * time.Minute)},
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range ms {
		if f.projects().merged[ms[i].Item] {
			ms[i].State, ms[i].MergeCommit = "merged", "b7e91c3"
		}
	}
	return ms, nil
}

func (f *Fake) Threads(ctx context.Context, q ThreadQuery) ([]ThreadMessage, error) {
	now := f.Now()
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	all := []ThreadMessage{
		{ID: 501, Project: "shop", From: "agent-06", To: "agent-01", FromTask: "20261221-m2-checkout-1e2f", ToTask: "20261221-m2-cart-7a8b", Kind: "blocker",
			Text: "Checkout needs Cart.Reserve(sku, qty) returning a hold id. Is it in your branch yet?", Thread: 501, Sent: at(9), Delivered: at(9), Read: at(8)},
		{ID: 502, Project: "shop", From: "agent-01", To: "agent-06", FromTask: "20261221-m2-cart-7a8b", ToTask: "20261221-m2-checkout-1e2f", Kind: "answer",
			Text: "Not yet. Signature per docs/contracts/cart.md §3: Reserve(ctx, sku, qty) (HoldID, error). Landing in ~20 min.", ReplyTo: 501, Thread: 501, Sent: at(8), Delivered: at(8), Read: at(8)},
		{ID: 503, Project: "shop", From: "agent-06", To: "agent-01", FromTask: "20261221-m2-checkout-1e2f", ToTask: "20261221-m2-cart-7a8b", Kind: "fyi",
			Text: "Building against a stub of that signature meanwhile.", ReplyTo: 502, Thread: 501, Sent: at(7), Delivered: at(7)},
		{ID: 498, Project: "shop", From: "agent-04", To: "agent-07", FromTask: "20261221-m2-email-3a4b", ToTask: "20261221-m2-pricing-9c0d", Kind: "handoff",
			Text: "Parking order emails: totals are stubbed in email/totals.go. Ping when Price() is merged.", Thread: 498, Sent: at(25), Delivered: at(25), Read: at(20)},
		{ID: 490, Project: "shop", From: "agent-05", To: "agent-03", FromTask: "20261221-m1-web-5e6f", ToTask: "20261221-m1-api-3c4d", Kind: "question",
			Text: "Does /v1/session return the user's display name?", Thread: 490, Sent: at(200), Delivered: at(200), Read: at(199)},
		{ID: 491, Project: "shop", From: "agent-03", To: "agent-05", FromTask: "20261221-m1-api-3c4d", ToTask: "20261221-m1-web-5e6f", Kind: "answer",
			Text: "Yes, as display_name.", ReplyTo: 490, Thread: 490, Sent: at(198), Delivered: at(198), Read: at(197)},
	}
	var out []ThreadMessage
	for _, m := range all {
		if (q.Project == "" || m.Project == q.Project) && (q.Task == "" || m.FromTask == q.Task || m.ToTask == q.Task) &&
			(q.Agent == "" || m.From == q.Agent || m.To == q.Agent) && (q.Kind == "" || m.Kind == q.Kind) &&
			(q.Thread == 0 || m.Thread == q.Thread) && m.ID > q.After {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b ThreadMessage) int { return int(a.ID - b.ID) })
	return out, nil
}

func (f *Fake) Jobs(ctx context.Context, q JobQuery) (*JobBoard, error) {
	now := f.Now()
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	zero, one := 0, 1
	jobs := []Job{
		{ID: "j-0192", Task: "20261221-m1-web-5e6f", Project: "shop", Agent: "agent-05", Kind: "check", Cmd: "npm test && npm run lint", CPU: 4, MemGB: 8, DiskGB: 10, Host: "build-1", State: "running", Queued: at(3), Started: at(2), CacheHit: true},
		{ID: "j-0193", Task: "20261221-m2-cart-7a8b", Project: "shop", Agent: "agent-01", Kind: "test", Cmd: "go test -race ./cart/...", CPU: 8, MemGB: 16, DiskGB: 10, Host: "build-2", State: "running", Queued: at(1), Started: at(1)},
		{ID: "j-0194", Task: "20261221-m2-checkout-1e2f", Project: "shop", Agent: "agent-06", Kind: "build", Cmd: "npm run build", CPU: 8, MemGB: 16, DiskGB: 20, State: "queued", Queued: at(1)},
		{ID: "j-0188", Task: "20261221-m2-pricing-9c0d", Project: "shop", Agent: "agent-07", Kind: "check", Cmd: "go test ./... && golangci-lint run", CPU: 4, MemGB: 8, DiskGB: 10, Host: "build-1", State: "done", ExitCode: &zero, Queued: at(9), Started: at(9), Ended: at(6), CacheHit: true},
		{ID: "j-0185", Task: "20261221-m2-cart-7a8b", Project: "shop", Agent: "agent-01", Kind: "test", Cmd: "go test ./cart/...", CPU: 4, MemGB: 8, DiskGB: 10, Host: "build-2", State: "failed", ExitCode: &one, Queued: at(30), Started: at(30), Ended: at(27), Artifacts: []int64{31}},
	}
	var out []Job
	for _, j := range jobs {
		open := j.State == "queued" || j.State == "starting" || j.State == "running"
		if (q.Project == "" || j.Project == q.Project) && (q.Task == "" || j.Task == q.Task) &&
			(q.State == "" || j.State == q.State || (q.State == "open" && open)) {
			out = append(out, j)
		}
	}
	return &JobBoard{
		Hosts: []BuildHostLoad{
			{Name: "build-1", Reachable: true, CPU: 16, MemGB: 64, DiskGB: 400, UsedCPU: 4, UsedMemGB: 8, UsedDiskGB: 10, Jobs: 1, CacheGB: 18.4, CacheEntries: 9, SeenAt: now},
			{Name: "build-2", Reachable: true, CPU: 8, MemGB: 32, DiskGB: 200, UsedCPU: 8, UsedMemGB: 16, UsedDiskGB: 10, Jobs: 1, CacheGB: 6.1, CacheEntries: 4, SeenAt: now},
			{Name: "build-3", Asleep: true, CPU: 8, MemGB: 32, DiskGB: 200, SeenAt: now.Add(-3 * time.Hour)},
		},
		Jobs: out, Waiting: time.Minute,
	}, nil
}

func (f *Fake) Artifacts(ctx context.Context, project, task string) ([]Artifact, error) {
	now := f.Now()
	all := []Artifact{
		{ID: 33, Task: "20261221-m1-web-5e6f", Project: "shop", Job: "j-0190", Agent: "agent-05", Name: "signup-mobile.png", Kind: "screenshot", Path: "/fleet/artifacts/shop/20261221-m1-web-5e6f/j-0190/signup-mobile.png", Size: 182_331, Mime: "image/png", At: now.Add(-15 * time.Minute)},
		{ID: 32, Task: "20261221-m1-web-5e6f", Project: "shop", Job: "j-0190", Agent: "agent-05", Name: "lighthouse.html", Kind: "report", Path: "/fleet/artifacts/shop/20261221-m1-web-5e6f/j-0190/lighthouse.html", Size: 412_009, Mime: "text/html", At: now.Add(-15 * time.Minute)},
		{ID: 31, Task: "20261221-m2-cart-7a8b", Project: "shop", Job: "j-0185", Agent: "agent-01", Name: "test-output.txt", Kind: "log", Path: "/fleet/artifacts/shop/20261221-m2-cart-7a8b/j-0185/test-output.txt", Size: 8_220, Mime: "text/plain", At: now.Add(-27 * time.Minute)},
	}
	var out []Artifact
	for _, a := range all {
		if (project == "" || a.Project == project) && (task == "" || a.Task == task) {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *Fake) ProjectApprovals(ctx context.Context, project string) ([]Approval, error) {
	now := f.Now()
	all := []Approval{
		{ID: 41, Kind: "merge", Project: "shop", Ref: "merge 7", Agent: "lead-shop", Task: "20261221-m1-web-5e6f", Tool: "merge",
			Reason: "m1-web touches migrations/0007_sessions.sql (risky: migrations/**)", State: "pending", At: now.Add(-2 * time.Minute), Expires: now.Add(70 * time.Hour)},
		{ID: 42, Kind: "spec", Project: "shop", Ref: "docs/specs/checkout.md @ 8d2e1f0", Agent: "lead-shop", Tool: "spec",
			Reason: "Checkout spec: guest checkout added, 3 lines removed on saved cards", State: "pending", At: now.Add(-30 * time.Minute), Expires: now.Add(60 * time.Hour)},
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Approval
	for _, a := range all {
		if d := f.projects().decided[a.ID]; d != "" {
			continue
		}
		if project == "" || a.Project == project {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *Fake) Decide(ctx context.Context, id int64, approve bool, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Role != RoleAdmin {
		return fmt.Errorf("403: approvals are for admins")
	}
	d := "denied"
	if approve {
		d = "approved"
	}
	f.projects().decided[id] = d
	f.record("decide %d %s %s", id, d, reason)
	return nil
}

func (f *Fake) Merge(ctx context.Context, r MergeRequest) (*Merge, error) {
	ms, _ := f.merges(f.Now())
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range ms {
		if m.Item == r.Task || m.Task == r.Task {
			if m.Review != "passed" || m.CI != "passed" || (len(m.Risky) > 0 && f.projects().decided[m.Approval] != "approved") {
				return nil, fmt.Errorf("merge %d is not ready: review %s, ci %s", m.ID, m.Review, m.CI)
			}
			f.projects().merged[m.Item] = true
			m.State = "merged"
			f.record("merge %s %s", r.Project, r.Task)
			return &m, nil
		}
	}
	return nil, fmt.Errorf("%s is not in the merge queue", r.Task)
}

func (f *Fake) Views(ctx context.Context, project string) ([]ViewSpec, error) {
	burndown := json.RawMessage(`{"title":"Burndown","order":1,"refresh":"1m","source":{"command":["./scripts/burndown","--json"],"format":"json"},"layout":"table","columns":[{"field":"day"},{"field":"open","format":"count","align":"right"},{"field":"merged","format":"count","align":"right"}]}`)
	builds := json.RawMessage(`{"title":"Builds","order":2,"refresh":"10s","source":{"fleet":"jobs"},"where":"state == \"queued\" || state == \"running\"","layout":"table","columns":[{"field":"id"},{"field":"agent"},{"field":"kind"},{"field":"host"},{"field":"state","format":"badge"}]}`)
	status := json.RawMessage(`{"title":"Status","order":3,"refresh":"1m","source":{"file":"docs/status.md"},"layout":"markdown"}`)
	checks := json.RawMessage(`{"title":"Checks","order":4,"refresh":"1m","source":{"command":["./scripts/checks","--short"],"format":"text"},"layout":"log"}`)
	return []ViewSpec{
		{Project: project, Name: "burndown", Title: "Burndown", File: "views/" + project + "/burndown.yaml", Spec: burndown},
		{Project: project, Name: "builds", Title: "Builds", File: "views/" + project + "/builds.yaml", Spec: builds},
		{Project: project, Name: "status", Title: "Status", File: "views/" + project + "/status.yaml", Spec: status},
		{Project: project, Name: "checks", Title: "Checks", File: "views/" + project + "/checks.yaml", Spec: checks},
	}, nil
}

func (f *Fake) ViewData(ctx context.Context, project, name string) ([]ViewData, error) {
	now := f.Now()
	switch name {
	case "burndown":
		return []ViewData{{Source: "command:./scripts/burndown --json", Format: "json", At: now.Add(-30 * time.Second),
			Data: json.RawMessage(`[{"day":"12-17","open":10,"merged":0},{"day":"12-18","open":9,"merged":1},{"day":"12-19","open":8,"merged":2},{"day":"12-20","open":7,"merged":2},{"day":"12-21","open":8,"merged":2}]`)}}, nil
	case "builds":
		return []ViewData{{Source: "jobs", Format: "json", At: now}}, nil
	case "status":
		return []ViewData{{Source: "file:docs/status.md", Format: "markdown", At: now, Text: "# " + project + "\n"}}, nil
	case "checks":
		return []ViewData{{Source: "command:./scripts/checks --short", Format: "text", At: now, Text: "ran on fleetd: ./scripts/checks --short\n"}}, nil
	}
	return nil, fmt.Errorf("no view %q in %s", name, project)
}

func (f *Fake) JobLog(ctx context.Context, id string, after int64) (string, int64, error) {
	logs := map[string]string{
		"j-0192": "$ npm test && npm run lint\n> shop-web@0.4.0 test\n> vitest run\n ✓ src/signup.test.ts (6)\n ✓ src/login.test.ts (9)\n Test Files  2 passed (2)\n",
		"j-0193": "$ go test -race ./cart/...\n=== RUN   TestReserveHoldsStock\n--- PASS: TestReserveHoldsStock (0.02s)\n=== RUN   TestReserveRefusesOversell\n",
		"j-0188": "$ go test ./... && golangci-lint run\nok  \tshop/pricing\t0.41s\n0 issues.\n",
		"j-0185": "$ go test ./cart/...\n--- FAIL: TestCartTotals (0.00s)\n    cart_test.go:41: total = 1999, want 2099\nFAIL\nFAIL\tshop/cart\t0.12s\n",
	}
	l, ok := logs[id]
	if !ok {
		return "", 0, fmt.Errorf("no job %q", id)
	}
	if after >= int64(len(l)) {
		return "", int64(len(l)), nil
	}
	return l[max(after, 0):], int64(len(l)), nil
}

// The shop's diffs (DiffClient): the cart branch has two commits and a snapshot of work in progress.

const (
	fakeCartTask    = "20261221-m2-cart-7a8b"
	fakeCartCommit1 = "3e1f0a7c9b2d4e6f8a0b1c2d3e4f5a6b7c8d9e0f"
	fakeCartCommit2 = "8c4d2b6e0f1a3c5e7a9b0c1d2e3f4a5b6c7d8e9f"
)

func (f *Fake) Timeline(ctx context.Context, task string) (*Timeline, error) {
	if task != fakeCartTask {
		return nil, fmt.Errorf("no diff for task %q", task)
	}
	now := f.Now()
	return &Timeline{Items: []TimelineItem{
		{Kind: TimelineBase, Ref: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Short: "a1b2c3d", Subject: "main", At: now.Add(-50 * time.Minute)},
		{Kind: TimelineCommit, Ref: fakeCartCommit1, Short: fakeCartCommit1[:7], Subject: "cart: the Cart service and its store", At: now.Add(-35 * time.Minute)},
		{Kind: TimelineCommit, Ref: fakeCartCommit2, Short: fakeCartCommit2[:7], Subject: "cart: Reserve holds stock for a checkout", At: now.Add(-12 * time.Minute)},
		{Kind: TimelineSnapshot, Ref: "refs/fleet/snap/" + fakeCartTask + "/4", Short: "snap 4", Subject: "work in progress", At: now.Add(-3 * time.Minute)},
	}}, nil
}

func (f *Fake) Diff(ctx context.Context, q DiffQuery) (*Diff, error) {
	if q.Task != fakeCartTask {
		return nil, fmt.Errorf("no diff for task %q", q.Task)
	}
	if q.Snapshot != 0 && q.Commit != "" {
		return nil, fmt.Errorf("a snapshot or a commit, not both")
	}
	store := FileDiff{Path: "cart/store.go", Status: DiffAdded, Added: 6, Hunks: []Hunk{{OldStart: 0, OldLines: 0, NewStart: 1, NewLines: 6, Lines: []DiffLine{
		{Kind: '+', New: 1, Text: "package cart"}, {Kind: '+', New: 2, Text: ""},
		{Kind: '+', New: 3, Text: "// Store keeps carts and the stock held for them."},
		{Kind: '+', New: 4, Text: "type Store interface {"}, {Kind: '+', New: 5, Text: "\tHold(ctx context.Context, sku string, qty int) (HoldID, error)"},
		{Kind: '+', New: 6, Text: "}"}}}}}
	reserve := FileDiff{Path: "cart/cart.go", Status: DiffModified, Added: 7, Deleted: 2, Hunks: []Hunk{{OldStart: 18, OldLines: 6, NewStart: 18, NewLines: 11, Header: "func (c *Cart) Add(sku string, qty int) error {", Lines: []DiffLine{
		{Kind: ' ', Old: 18, New: 18, Text: "\treturn nil"}, {Kind: ' ', Old: 19, New: 19, Text: "}"}, {Kind: ' ', Old: 20, New: 20, Text: ""},
		{Kind: '-', Old: 21, Text: "// Reserve is not there yet."}, {Kind: '-', Old: 22, Text: "func (c *Cart) Reserve() {}"},
		{Kind: '+', New: 21, Text: "// Reserve holds qty of sku for a checkout, so it cannot be sold twice."},
		{Kind: '+', New: 22, Text: "func (c *Cart) Reserve(ctx context.Context, sku string, qty int) (HoldID, error) {"},
		{Kind: '+', New: 23, Text: "\tif qty <= 0 {"}, {Kind: '+', New: 24, Text: "\t\treturn \"\", ErrBadQty"}, {Kind: '+', New: 25, Text: "\t}"},
		{Kind: '+', New: 26, Text: "\treturn c.store.Hold(ctx, sku, qty)"}, {Kind: '+', New: 27, Text: "}"},
		{Kind: ' ', Old: 23, New: 28, Text: ""}}}}}
	test := FileDiff{Path: "cart/cart_test.go", Status: DiffModified, Added: 6, Hunks: []Hunk{{OldStart: 40, OldLines: 2, NewStart: 40, NewLines: 8, Lines: []DiffLine{
		{Kind: ' ', Old: 40, New: 40, Text: "}"}, {Kind: ' ', Old: 41, New: 41, Text: ""},
		{Kind: '+', New: 42, Text: "func TestReserveRefusesOversell(t *testing.T) {"}, {Kind: '+', New: 43, Text: "\tc := newCart(t, 1)"},
		{Kind: '+', New: 44, Text: "\tif _, err := c.Reserve(ctx, \"sku-1\", 2); err == nil {"}, {Kind: '+', New: 45, Text: "\t\tt.Fatal(\"oversold\")"},
		{Kind: '+', New: 46, Text: "\t}"}, {Kind: '+', New: 47, Text: "}"}}}}}
	d := &Diff{Base: "main", Head: "fleet/agent-01/m2-cart", MergeBase: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"}
	switch {
	case q.Snapshot != 0:
		d.Head, d.Files = fmt.Sprintf("refs/fleet/snap/%s/%d", q.Task, q.Snapshot), []FileDiff{test}
	case q.Commit == fakeCartCommit1:
		d.Head, d.Files = q.Commit, []FileDiff{store}
	case q.Commit == fakeCartCommit2:
		d.Head, d.Files = q.Commit, []FileDiff{reserve}
	case q.Commit != "":
		return nil, fmt.Errorf("no commit %s on %s", q.Commit, q.Task)
	default:
		d.Files = []FileDiff{reserve, store}
	}
	if q.Path != "" {
		var keep []FileDiff
		for _, x := range d.Files {
			if x.Path == q.Path {
				keep = append(keep, x)
			}
		}
		d.Files = keep
	}
	if q.Stat {
		for i := range d.Files {
			d.Files[i].Hunks = nil
		}
	}
	return d, nil
}

var _ DiffClient = (*Fake)(nil)
