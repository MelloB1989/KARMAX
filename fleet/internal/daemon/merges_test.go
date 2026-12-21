package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// gitIn runs git in dir for a test and returns its trimmed output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mergeRig is a project on a real repo: code/shop, cloned from a bare origin, with its plan on main, and one build host on a fake.
type mergeRig struct {
	f      *Fleet
	boxes  map[string]*box
	desk   *fakeDesk
	hosts  *fakeHosts
	root   string
	canon  string
	origin string
	now    time.Time
}

func (r *mergeRig) tick() time.Time { r.now = r.now.Add(10 * time.Second); return r.now }

const mergePlan = `project: shop
checks:
  - {name: test, run: "go test ./..."}
risky: ["migrations/**"]
milestones:
  - id: m1
    title: Cart
    tasks:
      - {id: cart, title: Cart service}
      - {id: checkout, title: Checkout flow, depends_on: [cart]}
`

func newMergeRig(t *testing.T, planYAML string) *mergeRig {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "Ram")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "ram@example.com")
	}
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	gitIn(t, root, "init", "--quiet", "--bare", "-b", "main", origin)
	canon := filepath.Join(root, "code", "shop")
	gitIn(t, root, "clone", "--quiet", origin, canon)
	writeFile(t, filepath.Join(canon, ".fleet", "plan.yaml"), planYAML)
	writeFile(t, filepath.Join(canon, "README.md"), "shop\n")
	gitIn(t, canon, "add", "-A")
	gitIn(t, canon, "commit", "--quiet", "-m", "plan")
	gitIn(t, canon, "push", "--quiet", "-u", "origin", "main")

	f, boxes, d, _ := projectFleet(t, planYAML)
	f.git, f.cfg.Code = runGit, filepath.Join(root, "code")
	f.cfg.Merge.PushRemote, f.merges.fileRemotes = &origin, true
	f.cfg.Merge.ReviewModel = ""
	f.cfg.BuildHosts = map[string]config.BuildHost{"build-1": {Exec: []string{"docker", "--context", "build-1"}, SSH: "fleetbuild@build-1",
		Capacity: config.Capacity{CPU: 8, MemGB: 16, DiskGB: 100}, JobRoot: "/var/tmp/fleet-jobs", CacheDir: "/var/cache/fleet-deps"}}
	f.cfg.Compute = config.Compute{Image: "fleet-image", Default: config.Capacity{CPU: 2, MemGB: 4, DiskGB: 10},
		MaxJob: config.Capacity{CPU: 8, MemGB: 16, DiskGB: 100}, Timeout: time.Hour, MaxTimeout: 6 * time.Hour,
		QueueTimeout: 2 * time.Hour, AlertAfter: 10 * time.Minute, PerAgent: 4, Every: time.Second,
		ArtifactsDir: filepath.Join(f.cfg.StateDir, "artifacts"), KeepArtifacts: time.Hour, KeepLogs: time.Hour, MaxArtifactBytes: 1 << 20}
	hosts := newFakeHosts()
	f.sched.hosts = hosts
	f.sched.clock = func() time.Time { return t0 }
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	return &mergeRig{f: f, boxes: boxes, desk: d, hosts: hosts, root: root, canon: canon, origin: origin, now: t0}
}

// work commits on a task's branch in a worktree of the canonical repo, as an agent does, and returns the new head.
func (r *mergeRig) work(t *testing.T, branch, file, body string) string {
	t.Helper()
	wt := filepath.Join(r.root, "wt", strings.ReplaceAll(branch, "/", "-"))
	if _, err := os.Stat(wt); err != nil {
		gitIn(t, r.canon, "worktree", "add", "--quiet", "-b", branch, wt, "origin/main")
	}
	writeFile(t, filepath.Join(wt, file), body)
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "--quiet", "-m", "work on "+file)
	return gitIn(t, wt, "rev-parse", "HEAD")
}

// landElsewhere pushes a commit to origin's main from another clone: the base moves under a queued merge.
func (r *mergeRig) landElsewhere(t *testing.T, file, body string) string {
	t.Helper()
	other := filepath.Join(r.root, "other")
	if _, err := os.Stat(other); err != nil {
		gitIn(t, r.root, "clone", "--quiet", r.origin, other)
	}
	gitIn(t, other, "pull", "--quiet", "--ff-only")
	writeFile(t, filepath.Join(other, file), body)
	gitIn(t, other, "add", "-A")
	gitIn(t, other, "commit", "--quiet", "-m", "elsewhere: "+file)
	gitIn(t, other, "push", "--quiet", "origin", "main")
	return gitIn(t, other, "rev-parse", "HEAD")
}

// reported has the cart's agent commit file on its branch and report done; it returns the branch's head.
func (r *mergeRig) reported(t *testing.T, file, body string) string {
	t.Helper()
	cart := planTask(t, r.f, "cart")
	ft, err := r.f.db.Task(cart.Task)
	if err != nil {
		t.Fatal(err)
	}
	head := r.work(t, "fleet/"+ft.Agent+"/cart", file, body)
	if err := r.f.Done(ft.Agent, cart.Task, "done", "fleet/"+ft.Agent+"/cart", "", r.tick()); err != nil {
		t.Fatal(err)
	}
	return head
}

func (r *mergeRig) queue(t *testing.T) *ledger.Merge {
	t.Helper()
	if _, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", Queue: true, From: "lead-shop"}, r.tick()); err != nil {
		t.Fatal(err)
	}
	return r.merge(t)
}

func (r *mergeRig) merge(t *testing.T) *ledger.Merge {
	t.Helper()
	ms, err := r.f.db.Merges("shop", false)
	if err != nil || len(ms) == 0 {
		t.Fatalf("merges: %+v %v", ms, err)
	}
	return &ms[len(ms)-1]
}

// runChecks places and runs every queued check on the fake build host.
func (r *mergeRig) runChecks() {
	r.f.sched.last = time.Time{}
	r.f.tickJobs(context.Background(), r.tick())
	r.f.sched.wg.Wait()
}

// review files the reviewer's final report with a verdict, which carries the merge's nonce, and closes its task.
func (r *mergeRig) review(t *testing.T, text string) {
	t.Helper()
	m := r.merge(t)
	if m.ReviewTask == "" {
		t.Fatalf("no reviewer started: %+v", m)
	}
	text = strings.NewReplacer("VERDICT: pass", "VERDICT: pass "+m.Nonce, "VERDICT: changes ", "VERDICT: changes "+m.Nonce+" ").Replace(text)
	rt, err := r.f.db.Task(m.ReviewTask)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.f.db.AddRelay(ledger.Relay{From: rt.Agent, To: "lead-shop", Task: rt.ID, Text: text, At: r.tick(), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.f.Done(rt.Agent, rt.ID, "done", "", "", r.tick()); err != nil {
		t.Fatal(err)
	}
}

// rotate lets agents whose task is done start fresh sessions, free for the next task.
func (r *mergeRig) rotate() {
	r.f.Tick(context.Background(), r.tick()) // the done session is archived
	r.f.Settle()
	r.f.Tick(context.Background(), r.tick()) // and its fresh one is up
	r.f.Settle()
	r.f.tickMerges(context.Background(), r.tick()) // what a tick skipped while the plans pass held the project
}

func (r *mergeRig) mergeNow() (*fleetapi.Merge, error) {
	return r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", From: "lead-shop"}, r.tick())
}

func (r *mergeRig) alerts() []string {
	o := r.f.notify.(*outbox)
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.alerts...)
}

func (r *mergeRig) told(part string) bool {
	for _, s := range r.desk.toldLead() {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

// A queued branch waits on its review and checks, is refused while they are pending, and merges once they pass:
// the base moves on origin and in the canonical checkout, the plan task is merged and what depended on it runs.
func TestAQueuedMergeWaitsForItsGatesThenMergesAndReleasesWhatWaitedOnIt(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	head := r.reported(t, "cart.go", "package cart\n")
	m := r.queue(t)
	if m.State != ledger.MergeWaiting || m.Review != ledger.GatePending || m.CI != ledger.GatePending || m.Head != head ||
		m.Checked != head || len(m.Risky) != 0 || m.Approval != 0 || m.Item != "cart" || m.ReviewTask == "" || m.CIJob == "" {
		t.Fatalf("queued: %+v", m)
	}
	if pt := planTask(t, r.f, "cart"); pt.State != ledger.PlanQueued {
		t.Fatalf("the plan task is not queued: %+v", pt)
	}
	j, err := r.f.db.GetJob(m.CIJob)
	if err != nil || j.Kind != ledger.JobCheck || j.Agent != fleetdAgent || j.Project != "shop" || j.Cmd != "go test ./..." ||
		!strings.HasPrefix(j.Dir, filepath.Join(r.f.cfg.StateDir, "merges")) {
		t.Fatalf("check job: %+v %v", j, err)
	}
	if got := gitIn(t, j.Dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("the check's worktree is at %s, not the branch's head %s", got, head)
	}
	if _, err := r.mergeNow(); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("a merge with gates pending: %v", err)
	}

	r.runChecks()
	if r.hosts.did("ship "+m.CIJob+" fleetd:") != 1 {
		t.Fatalf("the check was not shipped from fleetd's worktree: %v", r.hosts.calls)
	}
	r.f.tickMerges(context.Background(), r.tick())
	if m = r.merge(t); m.CI != ledger.GatePassed || m.State != ledger.MergeWaiting {
		t.Fatalf("checks passed, review pending: %+v", m)
	}
	r.review(t, "Clean and tested.\nVERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	if m = r.merge(t); m.Review != ledger.GatePassed || m.State != ledger.MergeReady || !r.told("is ready") {
		t.Fatalf("every gate green: %+v %v", m, r.desk.toldLead())
	}

	got, err := r.mergeNow()
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ledger.MergeMerged || got.MergeCommit != head {
		t.Fatalf("merged: %+v", got)
	}
	if o := gitIn(t, r.origin, "rev-parse", "main"); o != head {
		t.Fatalf("origin's main is %s, not the fast-forwarded %s", o, head)
	}
	if c := gitIn(t, r.canon, "rev-parse", "refs/remotes/origin/main"); c != head {
		t.Fatalf("the canonical repo's origin/main is at %s, not %s", c, head)
	}
	// main is checked out there: fleetd never checks out in the shared code, so it stays, clean.
	if c := gitIn(t, r.canon, "rev-parse", "HEAD"); c == head || gitIn(t, r.canon, "status", "--porcelain") != "" {
		t.Fatalf("the canonical checkout of main moved to %s, or is dirty", c)
	}
	if pt := planTask(t, r.f, "cart"); pt.State != ledger.PlanMerged {
		t.Fatalf("plan task: %+v", pt)
	}
	if ft, _ := r.f.db.Task(m.Task); ft.Outcome != "merged" {
		t.Fatalf("the task is closed %q, not merged", ft.Outcome)
	}
	if ls, _ := r.f.db.Links("shop", true); len(ls) != 0 {
		t.Fatalf("links still open: %+v", ls)
	}
	if !r.told("merged into main") || !r.told("released checkout") {
		t.Fatalf("lead: %v", r.desk.toldLead())
	}
	if ws, _ := filepath.Glob(filepath.Join(r.f.mergesDir(), "[0-9]*")); len(ws) != 0 {
		t.Fatalf("worktrees left: %v", ws)
	}
	r.rotate()
	if co := planTask(t, r.f, "checkout"); co.State != ledger.PlanWorking {
		t.Fatalf("checkout was not released: %+v", co)
	}
}

// With no agent free, the review waits and starts on the first tick that finds one.
func TestAReviewWaitsForAFreeAgent(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	other := "agent-05"
	if planTask(t, r.f, "cart").Task != "" {
		if ft, _ := r.f.db.Task(planTask(t, r.f, "cart").Task); ft.Agent == "agent-05" {
			other = "agent-03"
		}
	}
	if err := r.f.Assign(context.Background(), other, "T9", "operator", "", r.tick()); err != nil {
		t.Fatal(err)
	}
	if m := r.queue(t); m.ReviewTask != "" || m.Review != ledger.GatePending {
		t.Fatalf("a review with nobody free: %+v", m)
	}
	r.f.tickMerges(context.Background(), r.tick())
	if m := r.merge(t); m.ReviewTask != "" {
		t.Fatalf("a review started on a busy fleet: %+v", m)
	}
	r.rotate() // the cart's agent starts fresh, free: but it wrote the branch
	if m := r.merge(t); m.ReviewTask != "" {
		t.Fatalf("the author's agent reviews its own branch: %+v", m)
	}
	if err := r.f.Done(other, "T9", "done", "", "", r.tick()); err != nil {
		t.Fatal(err)
	}
	r.rotate()
	m := r.merge(t)
	rt, err := r.f.db.Task(m.ReviewTask)
	if err != nil || rt.Agent != other {
		t.Fatalf("the review did not start once another agent was free: %+v %v", m, err)
	}
}

// A branch that touches a risky path waits for the operator's approval; the lead cannot give it, the operator can.
func TestARiskyPathWaitsOnTheOperatorsApproval(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	r.reported(t, "migrations/001_cart.sql", "CREATE TABLE cart (id int);\n")
	m := r.queue(t)
	if len(m.Risky) != 1 || m.Risky[0] != "migrations/001_cart.sql" || m.Approval == 0 {
		t.Fatalf("risky: %+v", m)
	}
	a, err := r.f.db.GetApproval(m.Approval)
	if err != nil || a.Kind != ledger.ApprovalMerge || a.Project != "shop" || a.State != ledger.Pending || !a.Expires.Equal(r.now.Add(72*time.Hour)) {
		t.Fatalf("approval: %+v %v", a, err)
	}
	if len(r.alerts()) == 0 || !strings.Contains(strings.Join(r.alerts(), "\n"), "fleetctl approve") {
		t.Fatalf("the operator was not told: %v", r.alerts())
	}
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	if m = r.merge(t); m.State != ledger.MergeWaiting {
		t.Fatalf("green but for the approval: %+v", m)
	}
	if _, err := r.mergeNow(); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "approval") {
		t.Fatalf("a merge waiting on its approval: %v", err)
	}
	if _, err := r.f.Decide(m.Approval, "lead-shop", false, true, "", r.tick()); !errors.Is(err, ErrRefused) {
		t.Fatalf("the lead approved its own merge: %v", err)
	}
	if _, err := r.f.Decide(m.Approval, "karmax", false, true, "", r.tick()); !errors.Is(err, ErrRefused) {
		t.Fatalf("a caller not verified as the operator approved a merge: %v", err)
	}
	if _, err := r.f.Decide(m.Approval, "operator", true, true, "", r.tick()); err != nil {
		t.Fatal(err)
	}
	if m = r.merge(t); m.State != ledger.MergeReady {
		t.Fatalf("approved: %+v", m)
	}
	if got, err := r.mergeNow(); err != nil || got.State != ledger.MergeMerged {
		t.Fatalf("merge: %+v %v", got, err)
	}
}

// A check that fails holds the merge and goes back to the agent; its next commit runs the gates again.
func TestAFailedCheckGoesBackToTheAgentAndANewCommitRunsTheGatesAgain(t *testing.T) {
	r := newMergeRig(t, strings.Replace(mergePlan, `"go test ./..."`, `"make test-fail"`, 1))
	r.reported(t, "cart.go", "package cart\n")
	m := r.queue(t)
	first := m.CIJob
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.rotate()
	r.f.tickMerges(context.Background(), r.tick())
	m = r.merge(t)
	if m.CI != ledger.GateFailed || m.State != ledger.MergeWaiting || !strings.Contains(m.Error, "make test-fail") {
		t.Fatalf("a failed check: %+v", m)
	}
	if !r.told("is held") {
		t.Fatalf("lead: %v", r.desk.toldLead())
	}
	pt := planTask(t, r.f, "cart")
	if pt.State != ledger.PlanWorking || pt.Task == m.Task {
		t.Fatalf("the plan task did not go back to work: %+v", pt)
	}
	ft, _ := r.f.db.Task(pt.Task)
	if !relayed(r.boxes[ft.Agent], "sent branch "+m.Branch+" back") || !relayed(r.boxes[ft.Agent], "make test-fail") {
		t.Fatalf("the agent was not told why: %v", r.boxes[ft.Agent].snapshotCalls())
	}
	r.f.tickMerges(context.Background(), r.tick())
	if again := r.merge(t); again.CIJob != first {
		t.Fatalf("gates re-ran while the agent works: %+v", again)
	}

	wt := filepath.Join(r.root, "wt", strings.ReplaceAll(m.Branch, "/", "-"))
	writeFile(t, filepath.Join(wt, "cart_test.go"), "package cart\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "--quiet", "-m", "fix")
	fix := gitIn(t, wt, "rev-parse", "HEAD")
	if err := r.f.Done(ft.Agent, ft.ID, "done", m.Branch, "", r.tick()); err != nil {
		t.Fatal(err)
	}
	r.f.tickMerges(context.Background(), r.tick())
	m = r.merge(t)
	if m.Head != fix || m.Task != ft.ID || m.CIJob == first || m.CI != ledger.GatePending || m.Review != ledger.GatePending || m.State != ledger.MergeWaiting {
		t.Fatalf("the new commit's gates: %+v", m)
	}
	if pt := planTask(t, r.f, "cart"); pt.State != ledger.PlanQueued {
		t.Fatalf("plan task: %+v", pt)
	}
}

// When the base moved since the checks ran, the merge rebases, runs the checks again on the result, and then merges.
func TestAMovedBaseRunsTheChecksAgainBeforeTheMerge(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	head := r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	if m := r.merge(t); m.State != ledger.MergeReady {
		t.Fatalf("ready: %+v", m)
	}
	other := r.landElsewhere(t, "docs.md", "docs\n")

	got, err := r.mergeNow()
	if err != nil {
		t.Fatal(err)
	}
	m := r.merge(t)
	if got.State != ledger.MergeRunning || m.CI != ledger.GatePending || m.Checked == head || m.Checked == "" {
		t.Fatalf("a rebased merge waits on its checks: %+v", m)
	}
	if parent := gitIn(t, r.f.cloneDir("shop"), "rev-parse", m.Checked+"^"); parent != other {
		t.Fatalf("the rebased commit's parent is %s, not the moved base %s", parent, other)
	}
	if _, err := r.mergeNow(); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second merge while it runs: %v", err)
	}
	r.runChecks()
	r.f.tickMerges(context.Background(), r.tick())
	m = r.merge(t)
	if m.State != ledger.MergeMerged {
		t.Fatalf("merged after the recheck: %+v", m)
	}
	if o := gitIn(t, r.origin, "rev-parse", "main"); o != m.MergeCommit || gitIn(t, r.origin, "rev-parse", "main^") != other {
		t.Fatalf("origin's main %s is not the rebased branch on %s", o, other)
	}
	if gitIn(t, r.origin, "show", "main:cart.go") != "package cart" {
		t.Fatal("the branch's change is not on main")
	}
}

// A branch that no longer rebases onto the base fails cleanly: nothing moves, no worktree is left, and the agent is told.
func TestAConflictFailsTheMergeCleanly(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	r.reported(t, "README.md", "shop, by the cart\n")
	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	other := r.landElsewhere(t, "README.md", "shop, by someone else\n")
	r.rotate()

	if _, err := r.mergeNow(); !errors.Is(err, ErrConflict) {
		t.Fatalf("a conflicting merge: %v", err)
	}
	m := r.merge(t)
	if m.State != ledger.MergeFailed || !strings.Contains(m.Error, "does not rebase cleanly onto main") || !strings.HasSuffix(m.Error, "conflict in README.md") {
		t.Fatalf("failed: %+v", m)
	}
	if o := gitIn(t, r.origin, "rev-parse", "main"); o != other {
		t.Fatalf("origin moved: %s", o)
	}
	if ws, _ := filepath.Glob(filepath.Join(r.f.mergesDir(), "[0-9]*")); len(ws) != 0 {
		t.Fatalf("worktrees left: %v", ws)
	}
	if out := gitIn(t, r.f.cloneDir("shop"), "worktree", "list"); strings.Contains(out, "merges/1-") {
		t.Fatalf("git still lists a merge worktree: %s", out)
	}
	if !r.told("failed") {
		t.Fatalf("lead: %v", r.desk.toldLead())
	}
	pt := planTask(t, r.f, "cart")
	ft, _ := r.f.db.Task(pt.Task)
	if pt.State != ledger.PlanWorking || !relayed(r.boxes[ft.Agent], "does not rebase cleanly") {
		t.Fatalf("the agent was not sent the conflict: %+v", pt)
	}
}

// fakeAsks is KARMAX's asks API: it records asks and decisions, and answers 409 to a second decision.
type fakeAsks struct {
	mu      sync.Mutex
	created []map[string]any
	decided []string
}

func (k *fakeAsks) serve(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer karmax-token" || r.Header.Get("X-Karmax-Client") != "fleet" {
		http.Error(w, "no", http.StatusForbidden)
		return
	}
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	switch {
	case r.URL.Path == "/api/asks":
		k.created = append(k.created, in)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "ask-1", "code": "K7", "state": "pending"})
	case strings.HasSuffix(r.URL.Path, "/decide"):
		if len(k.decided) > 0 {
			http.Error(w, `{"error":"already decided"}`, http.StatusConflict)
			return
		}
		k.decided = append(k.decided, r.URL.Path+" "+in["decision"].(string))
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "ask-1", "state": "decided"})
	default:
		http.NotFound(w, r)
	}
}

// With KARMAX's asks configured, a merge's approval goes out as an ask with a callback; the first answer wins.
func TestAMergeApprovalIsAKarmaxAskAndTheFirstAnswerWins(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	k := &fakeAsks{}
	srv := httptest.NewServer(http.HandlerFunc(k.serve))
	defer srv.Close()
	r.f.cfg.Karmax.Asks = &config.KarmaxAsks{URL: srv.URL, CallbackURL: "http://192.0.2.10:7070/"}
	r.f.SetAsks(outbound.KarmaxAsks{URL: srv.URL, Token: "karmax-token"})
	r.reported(t, "migrations/001_cart.sql", "CREATE TABLE cart (id int);\n")
	m := r.queue(t)
	if len(k.created) != 1 {
		t.Fatalf("asks: %+v", k.created)
	}
	ask := k.created[0]
	token, _ := ask["callback_token"].(string)
	if ask["kind"] != "merge" || ask["callback_url"] != "http://192.0.2.10:7070/v1/approvals/"+itoa(int(m.Approval))+"/callback" || len(token) != 64 {
		t.Fatalf("ask: %+v", ask)
	}
	if len(r.alerts()) != 0 {
		t.Fatalf("notified as well: %v", r.alerts())
	}
	a, _ := r.f.db.GetApproval(m.Approval)
	if a.AskID != "ask-1" {
		t.Fatalf("approval: %+v", a)
	}

	decided := []byte(`{"id":"ask-1","state":"decided","decision":"approve","decided_by":"operator","decided_via":"whatsapp"}`)
	if err := r.f.ApprovalCallback(m.Approval, "not-the-token", decided, r.tick()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a wrong token: %v", err)
	}
	if err := r.f.ApprovalCallback(m.Approval, token, decided, r.tick()); err != nil {
		t.Fatal(err)
	}
	if a, _ = r.f.db.GetApproval(m.Approval); a.State != ledger.Approved || a.DecidedBy != "operator via whatsapp" {
		t.Fatalf("approved in chat: %+v", a)
	}
	if err := r.f.ApprovalCallback(m.Approval, token, decided, r.tick()); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second answer: %v", err)
	}
	if _, err := r.f.Decide(m.Approval, "operator", true, false, "no", r.tick()); !errors.Is(err, ErrConflict) {
		t.Fatalf("a decision after the chat's: %v", err)
	}
	if len(k.decided) != 0 {
		t.Fatalf("fleetd closed an ask the chat decided: %v", k.decided)
	}

	// A decision made here closes the ask, so the chat says it was decided.
	id, err := r.f.fileProjectApproval(context.Background(), ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalSpec,
		Project: "shop", Ref: "99"}, "Merge a spec change", "docs/specs/cart.md", r.tick())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.Decide(id.ID, "operator", true, false, "not yet", r.tick()); err != nil {
		t.Fatal(err)
	}
	if len(k.decided) != 1 || !strings.HasSuffix(k.decided[0], "/api/asks/ask-1/decide deny") {
		t.Fatalf("the ask was not closed: %v", k.decided)
	}
}

func TestRiskyGlobsMatchAnyDepth(t *testing.T) {
	for _, c := range []struct {
		pat, name string
		want      bool
	}{
		{"migrations/**", "migrations/001.sql", true},
		{"migrations/**", "migrations/a/b/001.sql", true},
		{"migrations/**", "app/migrations/001.sql", false},
		{"**/secret.go", "internal/auth/secret.go", true},
		{"**/secret.go", "secret.go", true},
		{"internal/auth/*.go", "internal/auth/x/y.go", false},
		{".fleet/plan.yaml", ".fleet/plan.yaml", true},
	} {
		if got := globMatch(c.pat, c.name); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v", c.pat, c.name, got)
		}
	}
}
