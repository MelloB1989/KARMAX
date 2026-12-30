package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/mirror"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// freshRig is a pool whose repo shop has a source, a bare repo here, that another clone pushes to.
type freshRig struct {
	f      *Fleet
	boxes  map[string]*box
	source string // the bare repo
	canon  string // the shared clone
	other  string // somebody else's clone
	first  string // the commit all start at

	mu      sync.Mutex
	fetches int                             // from the source
	before  func(ctx context.Context) error // runs before each of them
	logs    []string
}

func newFreshRig(t *testing.T) *freshRig {
	t.Helper()
	root := t.TempDir()
	r := &freshRig{source: filepath.Join(root, "sources", "shop.git"), canon: filepath.Join(root, "code", "shop"), other: filepath.Join(root, "other")}
	for _, d := range []string{filepath.Dir(r.source), filepath.Dir(r.canon)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, root, "init", "--quiet", "--bare", "-b", "main", r.source)
	gitIn(t, root, "clone", "--quiet", r.source, r.other)
	r.first = r.push(t, "one")
	gitIn(t, root, "clone", "--quiet", r.source, r.canon)
	f, boxes := newPool(t)
	r.f, r.boxes = f, boxes
	f.cfg.Code, f.merges.fileRemotes = filepath.Dir(r.canon), true
	f.cfg.Sync.Fresh, f.cfg.Sync.Source = nil, filepath.Join(root, "sources", "{repo}.git")
	f.fresh.again = 20 * time.Millisecond
	f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if slices.Contains(args, r.source) {
			r.mu.Lock()
			if !slices.Contains(args, "^refs/heads/fleet/*") { // the fetch of all branches is not counted
				r.fetches++
			}
			before := r.before
			r.mu.Unlock()
			if before != nil {
				if err := before(ctx); err != nil {
					return "", err
				}
			}
		}
		return runGit(ctx, dir, args...)
	}
	f.Log = func(format string, a ...any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.logs = append(r.logs, fmt.Sprintf(format, a...))
	}
	t.Cleanup(f.Shutdown)
	return r
}

// push commits to the source's main from the other clone.
func (r *freshRig) push(t *testing.T, msg string) string {
	t.Helper()
	gitIn(t, r.other, "commit", "--quiet", "--allow-empty", "-m", msg)
	gitIn(t, r.other, "push", "--quiet", "origin", "HEAD:main")
	return gitIn(t, r.other, "rev-parse", "HEAD")
}

func (r *freshRig) set(before func(ctx context.Context) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.before = before
}

func (r *freshRig) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fetches
}

func (r *freshRig) run(ctx context.Context, agent, task string) error {
	_, err := r.f.Run(ctx, RunRequest{Brief: "go", Repo: "shop", Agent: agent, From: "karmax", Task: task}, t0)
	return err
}

func away(context.Context) error { return errors.New("connection refused") }

// The source moved: the agent is told its newest commit, which the shared clone has as origin/main. No branch and no
// checkout there moved.
func TestATaskStartsFromTheSourcesNewestCommit(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	head := r.push(t, "two")
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	got := relays(r.boxes["agent-02"])
	if len(got) != 1 || !strings.Contains(got[0], "[fleetd] Repo shop: base main is at commit "+head+", fetched from its source at ") ||
		!strings.Contains(got[0], "Start your worktree from exactly this commit") {
		t.Fatalf("brief = %q, want commit %s", got, head)
	}
	if o, l := gitIn(t, r.canon, "rev-parse", "origin/main"), gitIn(t, r.canon, "rev-parse", "main"); o != head || l != r.first {
		t.Errorf("origin/main at %s, want %s; main at %s, want %s", o, head, l, r.first)
	}
	if base, sha, err := r.f.db.TaskBase("T1"); err != nil || base != "main" || sha != head {
		t.Errorf("task's base = %s %s %v", base, sha, err)
	}
}

// A source that does not answer holds the task; it goes out with the new commit once it is back.
func TestATaskWaitsForItsSource(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	head := r.push(t, "two")
	r.set(away)
	done := make(chan error, 1)
	go func() { done <- r.run(context.Background(), "agent-02", "T1") }()
	for end := time.Now().Add(10 * time.Second); r.count() < 3; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the source is not tried again")
		}
	}
	if got := relays(r.boxes["agent-02"]); len(got) != 0 {
		t.Fatalf("started on old code: %q", got)
	}
	r.set(nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := relays(r.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "at commit "+head+", fetched") {
		t.Errorf("brief = %q", got)
	}
}

// A source away for as long as tasks wait: the task goes out saying so, and its giver is told once. The next does not wait.
func TestATaskGoesOutOnAnOldCopySayingSo(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.push(t, "two")
	r.set(away)
	r.f.fresh.hold = 300 * time.Millisecond
	start := time.Now()
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Errorf("waited %s only", d)
	}
	got := relays(r.boxes["agent-02"])
	if len(got) != 1 || !strings.Contains(got[0], "Repo shop could not be refreshed, this copy is 0 hours old: base main is at commit "+r.first) {
		t.Errorf("brief = %q", got)
	}
	told := relays(r.boxes["karmax"])
	if len(told) != 1 || !strings.Contains(told[0], "Task T1 went to agent-02 on a copy that may be old") {
		t.Errorf("giver told %q", told)
	}
	r.f.fresh.hold = time.Nanosecond // it fails since long ago
	if err := r.run(context.Background(), "agent-01", "T2"); err != nil {
		t.Fatal(err)
	}
}

// A caller with a deadline, as the projects pass has, is not kept: nothing is placed, and it tries again later.
func TestAPassIsNotKeptByASourceThatIsAway(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.set(away)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	err := r.run(ctx, "agent-02", "T1")
	var nf *NotFresh
	if !errors.As(err, &nf) || !errors.Is(err, ErrConflict) || time.Since(start) > 20*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
	if _, err := r.f.db.Task("T1"); err == nil {
		t.Error("a task was placed for it")
	}
}

// A source that failed long ago and is back: the next task gets its commit, whatever failed then, also with a deadline.
func TestAnOldFailureDoesNotSendATaskOutOnOldCode(t *testing.T) {
	t.Parallel()
	for name, tried := range map[string]time.Duration{"nobody asked since": time.Hour, "still failing a moment ago": 30 * time.Second} {
		r := newFreshRig(t)
		head := r.push(t, "two")
		r.f.fresh.loaded = true
		r.f.fresh.repos = map[string]*freshRepo{"shop main": {err: errors.New("away"), failing: time.Now().Add(-time.Hour), tried: time.Now().Add(-tried)}}
		ctx, cancel := context.WithTimeout(context.Background(), 2*FreshHold)
		defer cancel()
		if err := r.run(ctx, "agent-02", "T1"); err != nil {
			t.Fatal(name, err)
		}
		if got := relays(r.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "at commit "+head+", fetched") {
			t.Errorf("%s: brief = %q", name, got)
		}
	}
}

func TestTwoTasksShareOneFetch(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.set(func(context.Context) error { time.Sleep(200 * time.Millisecond); return nil })
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, a := range []string{"agent-01", "agent-02"} {
		wg.Go(func() { errs[i] = r.run(context.Background(), a, "T-"+a) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if n := r.count(); n != 1 {
		t.Errorf("%d fetches for two tasks at once, want 1", n)
	}
	r.f.Settle() // the fetches of the other branches read reuse too
	r.f.fresh.reuse = time.Nanosecond
	if err := r.run(context.Background(), "agent-03", "T3"); err != nil {
		t.Fatal(err)
	}
	if n := r.count(); n < 2 {
		t.Error("a fetch that is no longer young served again")
	}
}

// A fetch that hangs is cut at the limit. The limit bounds the reading of the base branch before the fetch too
// (a third of it, look): 2s leaves that read time enough on a loaded machine, so only the fetch hangs.
func TestAFetchThatHangsIsCut(t *testing.T) {
	t.Parallel()
	const limit = 2 * time.Second
	r := newFreshRig(t)
	r.set(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	r.f.fresh.limit, r.f.fresh.hold = limit, time.Nanosecond
	start := time.Now()
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < limit || d > 20*time.Second {
		t.Errorf("a hanging fetch kept the task %s, want it cut at %s", d, limit)
	}
	if got := relays(r.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "no answer in "+limit.String()) {
		t.Errorf("brief = %q", got)
	}
}

// The report says when a branch was not started from the commit the brief named.
func TestAReportSaysWhenItsBranchLacksTheBase(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	head := r.push(t, "two")
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	gitIn(t, r.canon, "branch", "fleet/agent-02/old", r.first)
	gitIn(t, r.canon, "branch", "fleet/agent-02/good", head)
	for branch, want := range map[string]string{
		"fleet/agent-02/old":    "fleet/agent-02/old does not contain the base commit this task was given (main at " + head + ")",
		"fleet/agent-02/good":   "",
		"fleet/agent-02/nobody": "could not be checked",
	} {
		if err := r.f.Tell(context.Background(), "agent-02", "karmax", "branch: "+branch, t0); err != nil {
			t.Fatal(err)
		}
		got := relays(r.boxes["karmax"])
		last := got[len(got)-1]
		if want == "" && strings.Contains(last, "[fleetd]") || !strings.Contains(last, want) {
			t.Errorf("report of %s = %q, want %q", branch, last, want)
		}
	}
}

func TestFreshOff(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.f.cfg.Sync.Fresh = ptr(false)
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	if got := relays(r.boxes["agent-02"]); r.count() != 0 || len(got) != 1 || strings.Contains(got[0], "[fleetd]") {
		t.Errorf("%d fetches, brief %q", r.count(), got)
	}
}

// Where nothing says where a repo comes from, its tasks do not wait: the brief says so, and the log once.
func TestARepoWithNoSourceDoesNotWait(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.f.cfg.Sync.Source = ""
	gitIn(t, r.canon, "remote", "remove", "origin")
	for _, a := range []string{"agent-01", "agent-02"} {
		if err := r.run(context.Background(), a, "T-"+a); err != nil {
			t.Fatal(err)
		}
		if got := relays(r.boxes[a]); len(got) != 1 || !strings.Contains(got[0], "no source known for this repo") {
			t.Errorf("brief = %q", got)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(slices.DeleteFunc(r.logs, func(l string) bool { return !strings.Contains(l, "is not refreshed before its tasks") })); n != 1 {
		t.Errorf("said %d times in the log, want once", n)
	}
	if told := relays(r.boxes["karmax"]); len(told) != 0 {
		t.Errorf("the giver is told of what is not configured: %q", told)
	}
}

// Where a repo is fetched from: what a person wrote first, never a push remote on this machine, and no token for an
// address that only the clone gives.
func TestSourceOfARepo(t *testing.T) {
	r := newFreshRig(t)
	f, ctx := r.f, context.Background()
	f.merges.fileRemotes = false
	t.Setenv("FRESH_TOKEN", "sekrit")
	origin := func(u string) { gitIn(t, r.canon, "remote", "set-url", "origin", u) }
	check := func(name, url, from string, token bool) {
		t.Helper()
		rem, by, err := f.source(ctx, "shop")
		if url == "" {
			if !errors.Is(err, errNoSource) {
				t.Errorf("%s: %q by %s, %v; want no source", name, rem.url, by, err)
			}
			return
		}
		if err != nil || rem.url != url || by != from || (len(rem.env) > 0) != token {
			t.Errorf("%s: %q by %q, token %v, %v; want %q by %q, token %v", name, rem.url, by, len(rem.env) > 0, err, url, from, token)
		}
	}
	f.cfg.Sync.Source = ""
	check("a path as origin", "", "", false)
	origin("https://example.com/org/shop.git")
	check("origin", "https://example.com/org/shop.git", "the clone's origin", false)
	f.cfg.ChatFetch.URL, f.cfg.ChatFetch.TokenEnv = "https://example.org/org/{repo}.git", "FRESH_TOKEN"
	check("origin elsewhere than the token's address", "https://example.com/org/shop.git", "the clone's origin", false)
	origin("https://example.org/org/shop.git")
	check("origin at the token's address", "https://example.org/org/shop.git", "the clone's origin", true)
	for _, local := range []string{"ssh://git@127.0.0.1/srv/shop.git", "git@localhost:shop.git", "ssh://git@[::1]:22/shop.git", "/srv/shop.git"} {
		f.cfg.Merge.PushRemotes = map[string]string{"shop": local}
		check("local push remote "+local, "https://example.org/org/shop.git", "the clone's origin", true)
	}
	f.cfg.Merge.PushRemotes = nil
	f.cfg.Merge.PushRemote = ptr("git@example.com:org/all.git")
	check("a push remote of another repo", "https://example.org/org/shop.git", "the clone's origin", true)
	f.cfg.Merge.PushRemotes = map[string]string{"shop": "git@example.com:org/shop.git"}
	check("push remote", "git@example.com:org/shop.git", "merge.push_remote", false)
	f.cfg.Sync.Source = "git@example.net:org/{repo}.git"
	check("sync.source", "git@example.net:org/shop.git", "sync.source", false)
	f.cfg.Sync.Sources = map[string]string{"shop": "git@example.net:old/store.git"}
	check("sync.sources", "git@example.net:old/store.git", "sync.source", false)
}

// An agent on another host gets its brief when that host's mirror has the commit it names.
func TestTheHostHasTheCommitBeforeTheBrief(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	source := filepath.Join(lp.tmp, "proj-source.git")
	linkGit(t, lp.tmp, "clone", "-q", "--bare", lp.canon, source)
	other := filepath.Join(lp.tmp, "other")
	linkGit(t, lp.tmp, "clone", "-q", source, other)
	head := linkCommit(t, other, "ahead")
	linkGit(t, other, "push", "-q", "origin", "HEAD:main")
	f.cfg.Sync.Fresh, f.merges.fileRemotes = nil, true
	f.cfg.Sync.Sources = map[string]string{"proj": source}
	t.Cleanup(f.Settle)
	var atBrief string
	lp.boxes["agent-02"].onRelay = func() { atBrief = linkGit(t, f.links.syncers["pc2"].MirrorPath("proj"), "rev-parse", "main") }
	if _, err := f.Run(context.Background(), RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: "karmax", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	got := relays(lp.boxes["agent-02"])
	if atBrief != head || len(got) != 1 || !strings.Contains(got[0], "at commit "+head) || strings.Contains(got[0], "does not have this commit yet") {
		t.Errorf("the host's main at the brief = %s, want %s; brief = %q", atBrief, head, got)
	}
}

// A lead hears at its start where its base is, as fetched then.
func TestALeadIsToldItsBase(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	d := &fakeDesk{}
	r.f.SetLeadDesk(d)
	head := r.push(t, "two")
	if _, err := r.f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	r.f.Settle()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.ContainsFunc(d.told, func(s string) bool {
		return strings.Contains(s, "base main is at commit "+head) && strings.Contains(s, "Plan from these commits")
	}) {
		t.Errorf("the lead was told %q, want commit %s", d.told, head)
	}
}

// A follow-up that opens a task again names the base anew.
func TestAReopenedTaskIsToldTheNewBase(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	ctx := context.Background()
	if err := r.run(ctx, "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	if err := r.f.Tell(ctx, "agent-02", "karmax", "done", t0); err != nil {
		t.Fatal(err)
	}
	reports, err := r.f.db.TaskReports("T1", 0)
	if err != nil || len(reports) == 0 {
		t.Fatal(reports, err)
	}
	if ok, err := r.f.db.CloseReported("T1", "agent-02", reports[len(reports)-1].ID, ledger.Relay{From: fleetdAgent, To: "karmax", Task: "T1", Kind: ledger.KindProgress, At: t0, Delivered: true}, t0.Add(time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	set(r.f, "agent-02", func(st *reconcile.State) { st.Done, st.DoneAt = true, t0.Add(time.Hour) })
	head := r.push(t, "two")
	r.f.Settle() // the fetches of the other branches read reuse too
	r.f.fresh.reuse = time.Nanosecond
	if err := r.f.Followup(ctx, "T1", "karmax", "more", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := relays(r.boxes["agent-02"])
	if last := got[len(got)-1]; !strings.Contains(last, "follow-up from karmax. more") || !strings.Contains(last, "at commit "+head) {
		t.Errorf("follow-up = %q, want commit %s", last, head)
	}
}

// Tasks held because their repo's source is away spend none of a pass's dispatches: the project after theirs starts.
func TestHeldTasksLeaveThePassToOtherProjects(t *testing.T) {
	t.Parallel()
	for _, state := range []string{ledger.PlanReady, ledger.PlanParked} {
		r := newFreshRig(t)
		f := r.f
		f.SetLeadDesk(&fakeDesk{})
		root := filepath.Dir(filepath.Dir(r.canon))
		api := filepath.Join(root, "sources", "api.git")
		gitIn(t, root, "clone", "--quiet", "--bare", r.source, api)
		gitIn(t, root, "clone", "--quiet", api, filepath.Join(root, "code", "api"))
		r.set(away)
		for id, tasks := range map[string]int{"api": 1, "a-shop": maxDispatches} { // a-shop's turn is first
			repo := strings.TrimPrefix(id, "a-")
			pl := ledger.Plan{Milestones: []ledger.Milestone{{Project: id, ID: "m1"}}}
			for i := range tasks {
				pl.Tasks = append(pl.Tasks, ledger.PlanTask{Project: id, ID: "t" + string(rune('1'+i)), Milestone: "m1", Title: "work"})
			}
			if err := errors.Join(f.db.PutProject(ledger.Project{ID: id, Repo: repo, Base: "main", State: ledger.ProjectActive}), f.db.ImportPlan(id, pl, t0)); err != nil {
				t.Fatal(err)
			}
		}
		held, err := f.db.PlanTasks("a-shop", "")
		if err != nil || len(held) != maxDispatches {
			t.Fatal(held, err)
		}
		if state == ledger.PlanParked { // each with an archived session to go on in
			for _, h := range held {
				sid, arch := "sid-"+h.ID, "agent-01/"+h.ID
				dir := filepath.Join(f.archiveRoot(), arch)
				if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"agent":"agent-01"}`), 0o600),
					f.db.EndSession(ledger.Session{ID: sid, Agent: "agent-01", ArchiveID: arch, Ended: t0}),
					f.db.UpdatePlanTask("a-shop", h.ID, ledger.PlanTaskUpdate{State: ptr(state), Session: &sid}, t0)); err != nil {
					t.Fatal(err)
				}
			}
		}
		f.tickPlans(context.Background(), t0)
		if ts, err := f.db.PlanTasks("api", ""); err != nil || ts[0].State != ledger.PlanWorking {
			t.Errorf("%s: the other project's task: %+v %v, want it working", state, ts, err)
		}
		held, _ = f.db.PlanTasks("a-shop", "")
		for _, h := range held {
			if h.Task != "" || h.Tries != 0 || h.State != state && (state == ledger.PlanParked || h.State != ledger.PlanReady) {
				t.Errorf("%s: a held task is %+v", state, h)
			}
		}
	}
}

// waitingFor starts a run whose source is away and returns once that was tried twice.
func (r *freshRig) waitingFor(t *testing.T, ctx context.Context, task string) chan error {
	t.Helper()
	r.set(away)
	done := make(chan error, 1)
	go func() { done <- r.run(ctx, "agent-02", task) }()
	for end := time.Now().Add(10 * time.Second); r.count() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the source is not tried again")
		}
	}
	return done
}

func ended(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the run still waits")
		return nil
	}
}

// A run that waits for its source is cancelled by its id, or by its caller going away; nothing is handed out when the
// source is back.
func TestACancelEndsTheWaitForASource(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"cancel", "caller gone"} {
		r := newFreshRig(t)
		ctx, gone := context.WithCancel(context.Background())
		defer gone()
		done := r.waitingFor(t, ctx, "T1")
		if how == "cancel" {
			if err := r.f.Cancel(context.Background(), "T1", "karmax", "", t0); err != nil {
				t.Fatal(err)
			}
		} else {
			gone()
		}
		err := ended(t, done)
		if err == nil || (how == "cancel") != errors.Is(err, errCancelled) {
			t.Errorf("%s: the run ended with %v", how, err)
		}
		r.set(nil)
		if got := relays(r.boxes["agent-02"]); len(got) != 0 {
			t.Errorf("%s: handed out all the same: %q", how, got)
		}
		if _, err := r.f.db.Task("T1"); err == nil {
			t.Errorf("%s: a task is on the ledger", how)
		}
		if err := r.f.Cancel(context.Background(), "T1", "karmax", "", t0); !errors.Is(err, ErrNoTask) {
			t.Errorf("%s: a second cancel: %v", how, err)
		}
	}
}

// fleetd's stop ends the wait at once, and says that nothing was started.
func TestAStopEndsTheWaitForASource(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	done := r.waitingFor(t, context.Background(), "T1")
	r.f.Shutdown()
	if err := ended(t, done); !errors.Is(err, ErrStopping) {
		t.Errorf("the run ended with %v", err)
	}
	if got := relays(r.boxes["agent-02"]); len(got) != 0 {
		t.Errorf("handed out: %q", got)
	}
}

// A source that did not work the last time either is tried once after a lull, not waited for again.
func TestASourceThatNeverWorksIsNotWaitedForAgain(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.set(away)
	r.f.fresh.loaded = true
	ago := time.Now().Add(-time.Hour)
	r.f.fresh.repos = map[string]*freshRepo{"shop main": {err: errors.New("away"), failing: ago, tried: ago}}
	done := make(chan error, 1)
	go func() { done <- r.run(context.Background(), "agent-02", "T1") }()
	if err := ended(t, done); err != nil {
		t.Fatal(err)
	}
	if got := relays(r.boxes["agent-02"]); r.count() == 0 || len(got) != 1 || !strings.Contains(got[0], "could not be refreshed") {
		t.Errorf("%d fetches, brief %q", r.count(), got)
	}
}

func TestReasonLeavesOutGitsHints(t *testing.T) {
	err := errors.New("git fetch: exit status 1: hint: Support for <GIT_DIR>/info/grafts is deprecated\nhint: and more of it\nerror: cannot lock ref")
	if got := reason(err); got != "git fetch: exit status 1: error: cannot lock ref" {
		t.Errorf("reason = %q", got)
	}
}

// unreadable breaks git in the shared clone until the returned func mends it, as a git sandbox that is down does.
func (r *freshRig) unreadable(t *testing.T) (mend func()) {
	t.Helper()
	head := filepath.Join(r.canon, ".git", "HEAD")
	if err := os.Rename(head, head+".away"); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(head+".away", head); err != nil {
			t.Error(err)
		}
	}
}

func (r *freshRig) logged(part string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, part) })
}

// Whatever keeps fleetd from knowing the base counts as a source that does not answer: the task waits, then goes out with
// a line that says so, the log has it, and its giver is told. None goes out without a word.
func TestNoTaskGoesOutWithoutALine(t *testing.T) {
	t.Parallel()
	inGit := func(r *freshRig, arg string, do func(ctx context.Context) (string, error)) {
		git := r.f.git
		r.f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
			if slices.Contains(args, arg) {
				return do(ctx)
			}
			return git(ctx, dir, args...)
		}
	}
	for name, c := range map[string]struct {
		breaks func(t *testing.T, r *freshRig)
		says   string
	}{
		"git fails, no base set": {func(t *testing.T, r *freshRig) { r.unreadable(t) }, "its base branch could not be read"},
		"git fails, base set by a project": {func(t *testing.T, r *freshRig) {
			if err := r.f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", Base: "main", State: ledger.ProjectActive}); err != nil {
				t.Fatal(err)
			}
			r.unreadable(t)
		}, "its base branch could not be read"},
		"the clone's origin cannot be read": {func(t *testing.T, r *freshRig) {
			r.f.cfg.Sync.Source = ""
			inGit(r, "remote.origin.url", func(context.Context) (string, error) { return "", errors.New("sandbox is down") })
		}, "sandbox is down"},
		"reading it hangs": {func(t *testing.T, r *freshRig) {
			r.f.cfg.Sync.Source, r.f.fresh.limit = "", 3*time.Second // a third of it reads the base branch first: time enough on a loaded machine
			inGit(r, "remote.origin.url", func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() })
		}, "deadline exceeded"},
		"a panic while reading": {func(t *testing.T, r *freshRig) {
			r.f.cfg.Sync.Source = ""
			inGit(r, "remote.origin.url", func(context.Context) (string, error) { panic("boom") })
		}, "fleetd failed: boom"},
		"a panic while fetching": {func(t *testing.T, r *freshRig) { r.set(func(context.Context) error { panic("boom") }) }, "fleetd failed: boom"},
		"the shared clone takes no ref": {func(t *testing.T, r *freshRig) {
			inGit(r, "+"+freshRef("main")+":refs/remotes/origin/main", func(context.Context) (string, error) { return "", errors.New("cannot lock ref") })
		}, "cannot lock ref"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFreshRig(t)
			r.push(t, "two")
			r.f.fresh.hold = 400 * time.Millisecond
			c.breaks(t, r)
			start := time.Now()
			if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d < 400*time.Millisecond {
				t.Errorf("it did not wait: %s", d)
			}
			got := relays(r.boxes["agent-02"])
			if len(got) != 1 || !strings.Contains(got[0], "Repo shop could not be refreshed, this copy is ") || !strings.Contains(got[0], c.says) {
				t.Errorf("brief = %q, want %q in it", got, c.says)
			}
			told := relays(r.boxes["karmax"])
			if len(told) != 1 || !strings.Contains(told[0], "Task T1 went to agent-02 on a copy that may be old") {
				t.Errorf("giver told %q", told)
			}
			if !r.logged("WARNING: task T1 went to agent-02") {
				t.Error("the log says nothing")
			}
		})
	}
}

// A clone that can be read again while its task waits: the task gets the source's commit.
func TestACloneThatCanBeReadAgain(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	head := r.push(t, "two")
	mend := r.unreadable(t)
	done := make(chan error, 1)
	go func() { done <- r.run(context.Background(), "agent-02", "T1") }()
	time.Sleep(300 * time.Millisecond)
	if got := relays(r.boxes["agent-02"]); len(got) != 0 {
		t.Fatalf("went out before: %q", got)
	}
	mend()
	if err := ended(t, done); err != nil {
		t.Fatal(err)
	}
	if got := relays(r.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "at commit "+head+", fetched") {
		t.Errorf("brief = %q", got)
	}
}

// A repo that fleetd never refreshes is not waited for, and its brief says so all the same.
func TestARepoThatIsNeverRefreshedHasALineToo(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	for agent, c := range map[string][2]string{"agent-01": {"group/shop", "not directly in the code directory"}, "agent-02": {"absent", "no git repo in fleetd's code directory"}} {
		if _, err := r.f.Run(context.Background(), RunRequest{Brief: "go", Repo: c[0], Agent: agent, From: "karmax", Task: "T-" + agent}, t0); err != nil {
			t.Fatal(err)
		}
		if got := relays(r.boxes[agent]); len(got) != 1 || !strings.Contains(got[0], "Repo "+c[0]+" was not refreshed") || !strings.Contains(got[0], c[1]) {
			t.Errorf("brief = %q", got)
		}
		if !r.logged("repo " + c[0] + " is not refreshed before its tasks") {
			t.Errorf("%s: the log says nothing", c[0])
		}
	}
}

// A git sandbox that fails with git's own exit code for "no" is not taken for a branch without the base.
func TestAReportsBaseThatCannotBeCheckedSaysSo(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	gitIn(t, r.canon, "branch", "fleet/agent-02/good", r.first)
	r.unreadable(t)
	notes := r.f.baseNotes(context.Background(), "agent-02", "branch: fleet/agent-02/good", t0)
	if len(notes) != 1 || !strings.Contains(notes[0], "could not be checked") {
		t.Errorf("notes = %q", notes)
	}
}

// A lead whose repo cannot be read hears that, not nothing.
func TestALeadHearsThatItsRepoCannotBeRead(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.unreadable(t)
	if got := r.f.leadBases(context.Background(), ledger.Project{ID: "shop", Repo: "shop", Base: "main"}); !strings.Contains(got, "Repo shop could not be refreshed") {
		t.Errorf("the lead is told %q", got)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if got := r.f.leadBases(gone, ledger.Project{ID: "shop", Repo: "shop", Base: "main"}); !strings.Contains(got, "fetch it yourself before you plan") {
		t.Errorf("the lead is told %q when there is no time to ask", got)
	}
}

// A dispatch has a fixed time for all its steps. Whatever part of them hangs, for as long as tasks have waited already, the
// brief goes out within it and with time to spare. 1/15 of the real times, as git itself runs at its own speed; the longest source there is still answers late.
func TestADispatchEndsInTimeWhateverHangs(t *testing.T) {
	t.Parallel()
	const scale = 15
	for _, hangs := range [][]string{{"reading"}, {"fetch"}, {"reading", "fetch"}, {"slow reading", "fetch"}, {"slow reading"}} {
		t.Run(strings.Join(hangs, " and "), func(t *testing.T) {
			t.Parallel()
			r := newFreshRig(t)
			f := r.f
			f.cfg.Sync.Source = "" // the clone's origin is read
			f.fresh.limit, f.fresh.again, f.fresh.hold = freshLimit/scale, freshAgain/scale, time.Hour
			long := time.Now().Add(-2 * time.Hour)
			f.fresh.loaded = true
			f.fresh.repos = map[string]*freshRepo{}
			git := f.git
			f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
				if slices.Contains(args, "remote.origin.url") {
					if slices.Contains(hangs, "reading") {
						<-ctx.Done()
						return "", ctx.Err()
					}
					if slices.Contains(hangs, "slow reading") {
						time.Sleep(freshLimit / 3 / scale * 8 / 10)
					}
				}
				return git(ctx, dir, args...)
			}
			if slices.Contains(hangs, "reading") {
				f.fresh.repos["shop "] = &freshRepo{err: errors.New("away"), failing: long, tried: time.Now()}
			}
			if slices.Contains(hangs, "fetch") {
				r.set(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
				f.fresh.repos["shop main"] = &freshRepo{err: errors.New("away"), failing: long, tried: long}
			}
			ctx, cancel := context.WithTimeout(context.Background(), dispatchTimeout/scale)
			defer cancel()
			start := time.Now()
			if err := r.run(ctx, "agent-02", "T1"); err != nil {
				t.Fatalf("after %s: %v", time.Since(start), err)
			}
			if d := time.Since(start); d > dispatchTimeout/scale*5/6 {
				t.Errorf("it took %s of %s", d, dispatchTimeout/scale)
			}
			if got := relays(r.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "[fleetd] Repo shop") {
				t.Errorf("brief = %q", got)
			}
		})
	}
}

// hangingRemote is a host on which every command hangs.
type hangingRemote struct{ mirror.Remote }

func (hangingRemote) Run(ctx context.Context, _ string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// The same with the host's sync: the fetch hangs, and so does everything on the host.
func TestADispatchEndsInTimeWhenItsHostHangsToo(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	const scale = 10
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	source := filepath.Join(lp.tmp, "proj-source.git")
	linkGit(t, lp.tmp, "clone", "-q", "--bare", lp.canon, source)
	f.cfg.Sync.Fresh, f.merges.fileRemotes = nil, true
	f.cfg.Sync.Sources = map[string]string{"proj": source}
	f.fresh.reuse = time.Nanosecond
	t.Cleanup(f.Shutdown)
	run := func(ctx context.Context, task string) error {
		_, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: "karmax", Task: task}, t0)
		return err
	}
	if err := run(context.Background(), "T1"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close("agent-02", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	set(f, "agent-02", func(st *reconcile.State) { st.Done, st.Task = false, "" })
	s := f.links.syncers["pc2"]
	s.Remote = hangingRemote{s.Remote}
	f.fresh.limit, f.fresh.again = freshLimit/scale, freshAgain/scale
	git := f.git
	f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if slices.Contains(args, source) {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return git(ctx, dir, args...)
	}
	long := time.Now().Add(-2 * time.Hour)
	f.fresh.mu.Lock()
	*f.fresh.repos["proj main"] = freshRepo{SHA: f.fresh.repos["proj main"].SHA, At: long, err: errors.New("away"), failing: long, tried: long}
	f.fresh.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), dispatchTimeout/scale)
	defer cancel()
	start := time.Now()
	if err := run(ctx, "T2"); err != nil {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
	if d := time.Since(start); d > dispatchTimeout/scale*9/10 {
		t.Errorf("it took %s of %s", d, dispatchTimeout/scale)
	}
	if got := relays(lp.boxes["agent-02"]); len(got) != 2 || !strings.Contains(got[1], "Repo proj could not be refreshed") {
		t.Errorf("briefs = %q", got)
	}
}

// A repo that could not be read an hour ago, and again cannot: its task waits, as that failure says nothing of this one.
func TestAReadingThatFailedLongAgoIsForgotten(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.f.fresh.hold = 500 * time.Millisecond
	r.f.fresh.loaded = true
	ago := time.Now().Add(-time.Hour)
	r.f.fresh.repos = map[string]*freshRepo{"shop ": {err: errors.New("away"), failing: ago, tried: ago}}
	r.unreadable(t)
	start := time.Now()
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Errorf("it waited %s only", d)
	}
}

// run --branch: the branch's newest commit is what the agent starts from, the base's stands beside it, and the report is
// held against the branch's. A branch the source has not is refused at once.
func TestATaskGoesOnWithAnExistingBranch(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	ctx := context.Background()
	gitIn(t, r.other, "checkout", "--quiet", "-b", "topic")
	gitIn(t, r.other, "commit", "--quiet", "--allow-empty", "-m", "topic")
	gitIn(t, r.other, "push", "--quiet", "origin", "topic")
	topic := gitIn(t, r.other, "rev-parse", "HEAD")
	gitIn(t, r.other, "checkout", "--quiet", "main")
	main := r.push(t, "two")
	run := func(agent, task, branch string, attach bool) error {
		_, err := r.f.Run(ctx, RunRequest{Brief: "go", Repo: "shop", Branch: branch, Agent: agent, From: "karmax", Task: task, Attach: attach}, t0)
		return err
	}
	want := func(agent string) {
		t.Helper()
		got := relays(r.boxes[agent])
		if len(got) != 1 || !strings.Contains(got[0], "branch topic is at commit "+topic+", fetched") || !strings.Contains(got[0], "base main is at commit "+main) ||
			!strings.Contains(got[0], "Start your worktree from exactly the commit of branch topic") {
			t.Errorf("%s's brief = %q, want topic at %s and main at %s", agent, got, topic, main)
		}
	}
	if err := run("agent-02", "T1", "topic", false); err != nil {
		t.Fatal(err)
	}
	want("agent-02")
	if base, sha, err := r.f.db.TaskBase("T1"); err != nil || base != "topic" || sha != topic {
		t.Errorf("the task starts from %s %s %v", base, sha, err)
	}
	if err := run("agent-01", "T2", "topic", true); err != nil { // its brief comes later, with its files
		t.Fatal(err)
	}
	if _, err := r.f.Brief(ctx, "T2", "karmax", "shop", "go", t0); err != nil {
		t.Fatal(err)
	}
	want("agent-01")
	start := time.Now()
	if err := run("agent-03", "T3", "no-such", false); !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "no-such") || time.Since(start) > 20*time.Second {
		t.Errorf("a branch that is not there: %v after %s", err, time.Since(start))
	}
	if _, err := r.f.db.Task("T3"); err == nil {
		t.Error("a task was placed for it")
	}
}

// The branches that a task does not name are fetched too, best effort: they neither hold it nor move a base.
func TestTheOtherBranchesAreFetchedToo(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	gitIn(t, r.other, "push", "--quiet", "origin", "HEAD:refs/heads/dev", "HEAD:refs/heads/fleet/agent-02/x")
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	r.f.fresh.wg.Wait() // no task waits for them
	if got := gitIn(t, r.canon, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/dev", "refs/remotes/origin/fleet", "refs/heads"); got != "refs/heads/main\nrefs/remotes/origin/dev" {
		t.Errorf("the shared clone has %q", got)
	}
	r = newFreshRig(t)
	head := r.push(t, "two")
	git := r.f.git
	r.f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if slices.Contains(args, r.source) && slices.Contains(args, "^refs/heads/fleet/*") {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return git(ctx, dir, args...)
	}
	start := time.Now()
	if err := r.run(context.Background(), "agent-02", "T1"); err != nil {
		t.Fatal(err)
	}
	if got := relays(r.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "at commit "+head+", fetched") || time.Since(start) > 10*time.Second {
		t.Errorf("brief after %s = %q", time.Since(start), got)
	}
}

// A branch that was force-pushed at its source is the source's on the agent's host too when the brief names it.
func TestAForcePushedBranchReachesTheHost(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, ctx := lp.f, context.Background()
	source, other := filepath.Join(lp.tmp, "proj-source.git"), filepath.Join(lp.tmp, "other")
	linkGit(t, lp.tmp, "clone", "-q", "--bare", lp.canon, source)
	linkGit(t, lp.tmp, "clone", "-q", source, other)
	linkGit(t, other, "checkout", "-q", "-b", "topic")
	linkCommit(t, other, "before")
	linkGit(t, other, "push", "-q", "origin", "topic")
	f.cfg.Sync.Fresh, f.merges.fileRemotes = nil, true
	f.cfg.Sync.Sources = map[string]string{"proj": source}
	t.Cleanup(f.Settle)
	m := f.links.syncers["pc2"].MirrorPath("proj")
	run := func(task string) string {
		t.Helper()
		set(f, "agent-02", func(st *reconcile.State) { st.Done, st.Task = false, "" })
		if _, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Branch: "topic", Agent: "agent-02", From: "karmax", Task: task}, t0); err != nil {
			t.Fatal(err)
		}
		if err := f.Close("agent-02", task, "done", "", "", t0); err != nil {
			t.Fatal(err)
		}
		got := relays(lp.boxes["agent-02"])
		return got[len(got)-1]
	}
	run("T1")
	linkGit(t, other, "reset", "-q", "--hard", "main")
	now := linkCommit(t, other, "after")
	linkGit(t, other, "push", "-q", "--force", "origin", "topic")
	brief := run("T2")
	if at := linkGit(t, m, "rev-parse", "topic"); at != now || !strings.Contains(brief, "branch topic is at commit "+now) || strings.Contains(brief, "does not have this commit yet") {
		t.Errorf("the host's topic is at %s, want %s; brief = %q", at, now, brief)
	}
	// Somebody's own commit on the host's copy: it stays, and the brief says so.
	mine := linkGit(t, m, "commit-tree", "-p", now, "-m", "mine", now+"^{tree}")
	linkGit(t, m, "update-ref", "refs/heads/topic", mine)
	linkGit(t, other, "reset", "-q", "--hard", "main")
	now = linkCommit(t, other, "again")
	linkGit(t, other, "push", "-q", "--force", "origin", "topic")
	brief = run("T3")
	if at := linkGit(t, m, "rev-parse", "topic"); at != mine ||
		!strings.Contains(brief, "Branch topic was rewritten on the remote: "+now+"; here is still "+mine+", with 1 commits that were never on the remote") ||
		!strings.Contains(brief, "does not have this commit yet") {
		t.Errorf("the host's topic is at %s, want %s; brief = %q", at, mine, brief)
	}
}

// A plan task's branch comes from the plan, and its dispatch names it.
func TestAPlanTasksBranchIsInItsBrief(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	r.f.SetLeadDesk(&fakeDesk{})
	gitIn(t, r.other, "push", "--quiet", "origin", "HEAD:refs/heads/topic")
	pl := ledger.Plan{Milestones: []ledger.Milestone{{Project: "shop", ID: "m1"}}, Tasks: []ledger.PlanTask{{Project: "shop", ID: "cart", Milestone: "m1", Title: "work", Branch: "topic"}}}
	if err := errors.Join(r.f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", Base: "main", State: ledger.ProjectActive}), r.f.db.ImportPlan("shop", pl, t0)); err != nil {
		t.Fatal(err)
	}
	r.f.tickPlans(context.Background(), t0)
	var got []string
	for _, b := range r.boxes {
		got = append(got, relays(b)...)
	}
	if !strings.Contains(strings.Join(got, "\n"), "branch topic is at commit "+r.first) {
		t.Errorf("briefs = %q", got)
	}
}

// pushTopic makes branch topic at the source, one commit ahead of main.
func (r *freshRig) pushTopic(t *testing.T, name string) string {
	t.Helper()
	gitIn(t, r.other, "checkout", "--quiet", "--detach", "origin/main")
	gitIn(t, r.other, "commit", "--quiet", "--allow-empty", "-m", name+time.Now().String()) // never the commit of a branch of that name before
	gitIn(t, r.other, "push", "--quiet", "--force", "origin", "HEAD:refs/heads/"+name)
	return gitIn(t, r.other, "rev-parse", "HEAD")
}

// A branch that is gone at the source keeps neither a follow-up nor begun work of a plan from going out: both start from
// the base and say so. A plan task that was never begun is not started from something else than its plan says.
func TestABranchThatIsGoneBlocksNoBegunWork(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	f, ctx := r.f, context.Background()
	f.SetLeadDesk(&fakeDesk{})
	r.pushTopic(t, "topic")
	if _, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "shop", Branch: "topic", Agent: "agent-02", From: "karmax", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.Tell(ctx, "agent-02", "karmax", "done", t0); err != nil {
		t.Fatal(err)
	}
	reports, err := f.db.TaskReports("T1", 0)
	if err != nil || len(reports) == 0 {
		t.Fatal(reports, err)
	}
	if ok, err := f.db.CloseReported("T1", "agent-02", reports[len(reports)-1].ID, ledger.Relay{From: fleetdAgent, To: "karmax", Task: "T1", Kind: ledger.KindProgress, At: t0, Delivered: true}, t0.Add(time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	set(f, "agent-02", func(st *reconcile.State) { st.Done, st.DoneAt = true, t0.Add(time.Hour) })
	gitIn(t, r.other, "push", "--quiet", "origin", ":refs/heads/topic")
	f.fresh.reuse = time.Nanosecond
	if err := f.Followup(ctx, "T1", "karmax", "more", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	want := "Branch topic is no longer at the repo's source, so this names the base instead. Repo shop: base main is at commit " + r.first
	got := relays(r.boxes["agent-02"])
	if last := got[len(got)-1]; !strings.Contains(last, "more") || !strings.Contains(last, want) {
		t.Errorf("follow-up = %q", last)
	}
	pl := ledger.Plan{Milestones: []ledger.Milestone{{Project: "shop", ID: "m1"}}, Tasks: []ledger.PlanTask{
		{Project: "shop", ID: "begun", Milestone: "m1", Title: "work", Branch: "topic"}, {Project: "shop", ID: "unbegun", Milestone: "m1", Title: "work", Branch: "topic"}}}
	if err := errors.Join(f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", Base: "main", State: ledger.ProjectActive}), f.db.ImportPlan("shop", pl, t0),
		f.db.UpdatePlanTask("shop", "begun", ledger.PlanTaskUpdate{State: ptr(ledger.PlanParked), Handoff: ptr("got half way")}, t0)); err != nil {
		t.Fatal(err)
	}
	f.tickPlans(ctx, t0.Add(3*time.Hour))
	if pt := planTask(t, f, "begun"); pt.State != ledger.PlanWorking {
		t.Errorf("the parked task is %+v", pt)
	}
	if pt := planTask(t, f, "unbegun"); pt.State != ledger.PlanReady || !strings.Contains(pt.Note, "topic") {
		t.Errorf("the task that was not begun is %+v", pt)
	}
	n := 0
	for _, b := range r.boxes {
		for _, m := range relays(b) {
			if strings.Contains(m, "got half way") && strings.Contains(m, want) {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("%d briefs of the parked task name the base", n)
	}
}

// "feature" is gone at the source and "feature/x" is new, then the other way round: old names keep no task waiting.
func TestAnOldBranchInTheWayOfAName(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	run := func(agent, branch, sha, old string) {
		t.Helper()
		if _, err := r.f.Run(context.Background(), RunRequest{Brief: "go", Repo: "shop", Branch: branch, Agent: agent, From: "karmax", Task: "T-" + agent}, t0); err != nil {
			t.Fatal(err)
		}
		got := relays(r.boxes[agent])
		if len(got) != 1 || !strings.Contains(got[0], "branch "+branch+" is at commit "+sha+", fetched") || strings.Contains(got[0], "still has the old branch") != (old != "") || !strings.Contains(got[0], old) {
			t.Errorf("%s: brief = %q, want commit %s and %q", branch, got, sha, old)
		}
		if at := gitIn(t, r.canon, "cat-file", "-t", sha); at != "commit" {
			t.Errorf("%s: the shared clone has %s as %q", branch, sha, at)
		}
	}
	run("agent-01", "feature", r.pushTopic(t, "feature"), "")
	gitIn(t, r.other, "push", "--quiet", "origin", ":refs/heads/feature")
	start := time.Now()
	run("agent-02", "feature/x", r.pushTopic(t, "feature/x"), "the old branch feature,")
	gitIn(t, r.other, "push", "--quiet", "origin", ":refs/heads/feature/x")
	run("agent-03", "feature", r.pushTopic(t, "feature"), "")
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("they waited %s", d)
	}
}

// Another host's agents' branches do not reach a host's mirror: a run on such a branch is refused there with the reason.
func TestAnAgentsBranchOfAnotherHostIsRefused(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, ctx := lp.f, context.Background()
	source := filepath.Join(lp.tmp, "proj-source.git")
	linkGit(t, lp.tmp, "clone", "-q", "--bare", lp.canon, source)
	linkGit(t, source, "branch", "fleet/agent-01/x", "main")
	f.cfg.Sync.Fresh, f.merges.fileRemotes = nil, true
	f.cfg.Sync.Sources = map[string]string{"proj": source}
	t.Cleanup(f.Settle)
	run := func(agent, task string) error {
		_, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Branch: "fleet/agent-01/x", Agent: agent, From: "karmax", Task: task}, t0)
		return err
	}
	if err := run("agent-02", "T1"); !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "are not sent to other hosts") {
		t.Errorf("on another host: %v", err)
	}
	if got := relays(lp.boxes["agent-02"]); len(got) != 0 {
		t.Errorf("it had a brief: %q", got)
	}
	if err := run("agent-01", "T2"); err != nil {
		t.Errorf("on fleetd's own: %v", err)
	}
	// Begun work goes on, from the base.
	if err := errors.Join(f.assign("agent-02", "T3", "karmax", t0), f.db.SetTaskRepo("T3", "proj"), f.db.SetTaskStart("T3", "fleet/agent-01/x")); err != nil {
		t.Fatal(err)
	}
	note, err := f.handout(ctx, "agent-02", "proj", "", "T3", "karmax", false, t0)
	if err != nil || !strings.Contains(note, "cannot get to this host") || !strings.Contains(note, "base main is at commit") {
		t.Errorf("begun work: %q, %v", note, err)
	}
}

// Push, then run: a named branch is asked for each time, also when it was fetched, or was not there, a moment ago. Two who
// ask at the same moment share the fetch.
func TestANamedBranchIsAskedForEachTime(t *testing.T) {
	t.Parallel()
	r := newFreshRig(t)
	ctx := context.Background()
	r.f.fresh.again = time.Minute
	run := func(agent string) error {
		_, err := r.f.Run(ctx, RunRequest{Brief: "go", Repo: "shop", Branch: "topic", Agent: agent, From: "karmax", Task: "T-" + agent}, t0)
		return err
	}
	if err := run("agent-01"); !errors.Is(err, errNoBranch) {
		t.Fatalf("a branch that is not there: %v", err)
	}
	for _, agent := range []string{"agent-02", "agent-03"} {
		sha := r.pushTopic(t, "topic")
		if err := run(agent); err != nil {
			t.Fatal(err)
		}
		if got := relays(r.boxes[agent]); len(got) != 1 || !strings.Contains(got[0], "branch topic is at commit "+sha+", fetched") {
			t.Errorf("brief = %q, want commit %s", got, sha)
		}
	}
	before := r.count()
	r.set(func(context.Context) error { time.Sleep(500 * time.Millisecond); return nil })
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if b, err := r.f.freshen(ctx, "shop", "", "topic", 0); err != nil || b.why != "" {
				t.Errorf("%+v, %v", b, err)
			}
		})
	}
	wg.Wait()
	if n := r.count() - before; n != 1 {
		t.Errorf("%d fetches for two at once, want 1", n)
	}
}
