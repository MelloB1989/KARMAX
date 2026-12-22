package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// gitRepos is a bare remote and a clone of it with main pushed.
func gitRepos(t *testing.T) (remote, repo string) {
	t.Helper()
	dir := t.TempDir()
	remote, repo = filepath.Join(dir, "remote.git"), filepath.Join(dir, "repo")
	sh(t, dir, "git", "init", "-q", "--bare", "-b", "main", remote)
	sh(t, dir, "git", "clone", "-q", remote, repo)
	put(t, repo, "README", "hello\n")
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-qm", "first")
	sh(t, repo, "git", "push", "-q", "origin", "main")
	return remote, repo
}

// worktree adds a locked worktree of repo at path on branch, with a commit
// pushed, as an agent leaves it when it reports.
func worktree(t *testing.T, repo, path, branch string) {
	t.Helper()
	sh(t, repo, "git", "worktree", "add", "-q", "-b", branch, path)
	sh(t, repo, "git", "worktree", "lock", "--reason", "fleet", path)
	put(t, path, "a.go", "package a\n")
	sh(t, path, "git", "add", "-A")
	sh(t, path, "git", "commit", "-qm", "work")
	sh(t, path, "git", "push", "-q", "origin", branch)
}

func sh(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", argv, err, out)
	}
	return strings.TrimSpace(string(out))
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// rescueLocally runs the rescue script here, for a container's worktrees
// too; fleetd's git may push to the tests' remotes on disk.
func rescueLocally(t *testing.T, f *Fleet) {
	t.Helper()
	useGitOptions(t, safegit.Options{Trusted: f.repoTrusted, Protocols: "file:ssh:https"})
	in := f.cleanIn
	f.cleanIn = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
		switch script {
		case agent.RescueScript:
			return f.rescueHere(ctx, args...)
		case agent.SessionUsingScript:
			return nil, nil
		}
		return in(ctx, worker, script, args...)
	}
}

func eventsOf(t *testing.T, f *Fleet, kind string) []ledger.Event {
	t.Helper()
	evs, err := f.db.EventsWhere(ledger.EventQuery{Kinds: []string{kind}})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// When a task ends, its worktrees go once the session is archived: the one
// it reported, clean, is removed; one made while it was open with changes
// not committed is rescued, then removed; one with commits no remote has,
// under the shared code, is rescued to a ref, its branch not pushed, then
// removed. A sibling slot's is not touched.
func TestATasksWorktreesAreRescuedAndRemovedWhenItEnds(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, boxes, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	rescueLocally(t, f)
	remote, repo := gitRepos(t)
	wt := t.TempDir()
	clean, dirty := filepath.Join(wt, "repo.agent-01-clean"), filepath.Join(wt, "repo.agent-01-dirty")
	unpushed := filepath.Join(f.cfg.Code, ".worktrees", "agent-01", "unpushed")
	theirs := filepath.Join(wt, "repo.agent-01-theirs")
	for p, br := range map[string]string{clean: "fleet/agent-01/clean", dirty: "fleet/agent-01/dirty", unpushed: "fleet/agent-01/unpushed", theirs: "fleet/agent-01/theirs"} {
		worktree(t, repo, p, br)
	}
	put(t, dirty, "a.go", "package a // half done\n")
	put(t, unpushed, "b.go", "package a\n")
	sh(t, unpushed, "git", "add", "-A")
	sh(t, unpushed, "git", "commit", "-qm", "more")
	head := sh(t, unpushed, "git", "rev-parse", "HEAD")
	pushed := sh(t, remote, "git", "rev-parse", "fleet/agent-01/unpushed")

	base := time.Now().Truncate(time.Second)
	made := base.Add(-5 * time.Minute).Unix()
	b := boxes["agent-01"]
	b.transcript["s-agent-01"] = transcript
	b.wts = []agent.Worktree{
		{Path: clean, Branch: "fleet/agent-01/clean"},
		{Path: dirty, Branch: "fleet/agent-01/dirty", Dirty: 1, Created: made},
		{Path: unpushed, Branch: "fleet/agent-01/unpushed", Unpushed: 1, Created: made},
		{Path: theirs, Branch: "fleet/agent-01/theirs", Dirty: 1, Created: made, UsedBySlot: 2},
	}
	f.Tick(context.Background(), base.Add(-20*time.Minute))
	if err := f.Assign(context.Background(), "agent-01", "t1", "operator", "", base.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := f.Done("agent-01", "t1", "done", "fleet/agent-01/clean", "", base.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.Tick(context.Background(), base.Add(time.Minute))
	f.cleanWG.Wait()

	for _, p := range []string{clean, dirty, unpushed} {
		if exists(p) {
			t.Errorf("%s is still there", p)
		}
	}
	if !exists(theirs) {
		t.Error("the sibling's worktree was removed")
	}
	rows, _ := f.db.TaskWorktrees("t1")
	if len(rows) != 3 {
		t.Fatalf("rows: %+v", rows)
	}
	refs := map[string]string{}
	for _, r := range rows {
		if r.Removed.IsZero() {
			t.Errorf("not removed: %+v", r)
		}
		refs[r.Path] = r.RescuedRef
	}
	if refs[clean] != "" || !strings.HasPrefix(refs[dirty], "refs/fleet/rescue/t1/") || !strings.HasPrefix(refs[unpushed], "refs/fleet/rescue/t1/") {
		t.Errorf("refs: %v", refs)
	}
	sh(t, remote, "git", "rev-parse", "--verify", refs[dirty])
	if got := sh(t, remote, "git", "rev-parse", refs[unpushed]); got != head {
		t.Errorf("rescue ref at %s, want %s", got, head)
	}
	if got := sh(t, remote, "git", "rev-parse", "fleet/agent-01/unpushed"); got != pushed {
		t.Errorf("the rescue published the branch: at %s, want %s", got, pushed)
	}
	for _, br := range []string{"fleet/agent-01/clean", "fleet/agent-01/dirty", "fleet/agent-01/unpushed"} {
		sh(t, repo, "git", "rev-parse", "--verify", br) // the branches stay
	}
	if n := len(eventsOf(t, f, "fleet.worktree.removed")); n != 3 {
		t.Errorf("%d removed events, want 3", n)
	}
	if n := len(eventsOf(t, f, "fleet.worktree.rescued")); n != 2 {
		t.Errorf("%d rescued events, want 2", n)
	}
}

// A rescue that cannot be pushed keeps the worktree, says so once, and is
// tried again every tick until it goes.
func TestAWorktreeWhoseRescueCannotBePushedIsKeptAndTriedAgain(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, boxes, _ := newSlots(t)
	rescueLocally(t, f)
	remote, repo := gitRepos(t)
	dirty := filepath.Join(t.TempDir(), "repo.agent-01-dirty")
	worktree(t, repo, dirty, "fleet/agent-01/dirty")
	put(t, dirty, "a.go", "package a // half done\n")
	sh(t, repo, "git", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "nowhere.git"))

	base := time.Now().Truncate(time.Second)
	b := boxes["agent-01"]
	b.transcript["s-agent-01"] = transcript
	b.wts = []agent.Worktree{{Path: dirty, Branch: "fleet/agent-01/dirty", Dirty: 1}}
	f.Tick(context.Background(), base.Add(-20*time.Minute))
	_ = f.Assign(context.Background(), "agent-01", "t1", "operator", "", base.Add(-10*time.Minute))
	_ = f.Done("agent-01", "t1", "done", "fleet/agent-01/dirty", "", base.Add(-time.Minute))
	f.Tick(context.Background(), base.Add(time.Minute))
	f.cleanWG.Wait()

	if !exists(dirty) {
		t.Fatal("removed with its work unpushed")
	}
	rows, _ := f.db.TaskWorktrees("t1")
	if len(rows) != 1 || rows[0].State != ledger.WorktreeRescuePending || !rows[0].Removed.IsZero() {
		t.Fatalf("rows: %+v", rows)
	}
	f.scheduleCleanup(context.Background(), base.Add(2*time.Minute))
	f.cleanWG.Wait()
	if n := len(eventsOf(t, f, "fleet.worktree.rescue_pending")); n != 1 {
		t.Errorf("%d rescue_pending events, want 1", n)
	}

	sh(t, repo, "git", "remote", "set-url", "origin", remote)
	f.scheduleCleanup(context.Background(), base.Add(3*time.Minute))
	f.cleanWG.Wait()
	if exists(dirty) {
		t.Fatal("still there once the remote is back")
	}
	rows, _ = f.db.TaskWorktrees("t1")
	if rows[0].Removed.IsZero() || rows[0].RescuedRef == "" {
		t.Fatalf("rows: %+v", rows)
	}
	sh(t, remote, "git", "rev-parse", "--verify", rows[0].RescuedRef)
}

func TestTaskOfWorktree(t *testing.T) {
	t.Parallel()
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ended := []ledger.Task{
		{ID: "t1", Branch: "fleet/agent-01/x", Assigned: at(0), Closed: at(10)},
		{ID: "t2", Assigned: at(20), Closed: at(30)},
	}
	for _, tc := range []struct {
		name string
		w    agent.Worktree
		sib  []ledger.Task
		open map[string]string
		want string
	}{
		{name: "its branch", w: agent.Worktree{Branch: "fleet/agent-01/x"}, want: "t1"},
		{name: "made while open", w: agent.Worktree{Created: at(25).Unix()}, want: "t2"},
		{name: "made between tasks", w: agent.Worktree{Created: at(15).Unix()}},
		{name: "no time, no branch", w: agent.Worktree{Branch: "fleet/agent-01/y"}},
		{name: "a sibling works in it", w: agent.Worktree{Branch: "fleet/agent-01/x", UsedBySlot: 2}},
		{name: "a sibling's task was open too", w: agent.Worktree{Created: at(25).Unix()}, sib: []ledger.Task{{ID: "s1", Assigned: at(22)}}},
		{name: "before the sibling's task", w: agent.Worktree{Created: at(21).Unix()}, sib: []ledger.Task{{ID: "s1", Assigned: at(22)}}, want: "t2"},
		{name: "its branch, made while a sibling's task was open", w: agent.Worktree{Branch: "fleet/agent-01/x", Created: at(25).Unix()},
			sib: []ledger.Task{{ID: "s1", Assigned: at(22)}}},
		{name: "its branch, an open task names it too", w: agent.Worktree{Branch: "fleet/agent-01/x"},
			open: map[string]string{"fleet/agent-01/x": "o1"}},
		{name: "made while open, an open task names its branch", w: agent.Worktree{Branch: "fleet/agent-01/z", Created: at(25).Unix()},
			open: map[string]string{"fleet/agent-01/z": "o1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := taskOfWorktree(tc.w, ended, tc.sib, tc.open, at(40))
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("got %q %v, want %q", got, ok, tc.want)
			}
		})
	}
}

// The backlog: fleetctl cleanup rescues a stale worktree a done task's row
// names, kept for its work, then removes it; a dry run says so and touches
// nothing; the scheduled pass never does, and keeps it. One no row names,
// or a parked task's, is never forced: it is kept and said, and only
// fleetctl cleanup release --drop rescues and removes the former.
func TestFleetctlCleanupRescuesTheBacklog(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	steps := fakeRescueHere(t, f)
	dir := filepath.Join(f.cfg.Code, ".worktrees", "agent-01")
	old, stray, parked := filepath.Join(dir, "old"), filepath.Join(dir, "stray"), filepath.Join(dir, "parked")
	for _, p := range []string{old, stray, parked} {
		put(t, mkdir(t, p), "a.go", "package a // left behind\n")
	}
	now := t0
	_ = f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*24*time.Hour))
	_ = f.db.CloseTask("t1", now.Add(-9*24*time.Hour), "done", "fleet/agent-01/old", "")
	_ = f.db.OpenTask("t2", "agent-01:2", "operator", now.Add(-10*24*time.Hour))
	_ = f.db.CloseTask("t2", now.Add(-9*24*time.Hour), "parked", "", "")
	_, _ = f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t1", Agent: "agent-01", Path: old, Branch: "fleet/agent-01/old", Recorded: now.Add(-9 * 24 * time.Hour), State: ledger.WorktreeLeft})
	_, _ = f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t2", Agent: "agent-01:2", Path: parked, Branch: "fleet/agent-01/parked", Recorded: now.Add(-9 * 24 * time.Hour), State: ledger.WorktreeOpen})
	items := func() []fleetapi.CleanupItem {
		var out []fleetapi.CleanupItem
		for _, p := range []string{old, stray, parked} {
			out = append(out, fleetapi.CleanupItem{Path: p, Action: fleetapi.CleanupKept, Bytes: 4096, Why: "uncommitted changes in " + p})
		}
		return out
	}
	later := now.Add(time.Hour)

	sched := f.rescueKept(context.Background(), "", items(), later, false, true, later)
	for _, it := range sched {
		if it.Action != fleetapi.CleanupKept || !exists(it.Path) {
			t.Fatalf("the scheduled pass: %+v", it)
		}
	}
	if s := steps(); len(s) != 0 {
		t.Fatalf("the scheduled pass ran the rescue: %q", s)
	}
	dry := f.rescueKept(context.Background(), "", items(), later, true, false, later)
	if dry[0].Action != fleetapi.CleanupWould || !strings.Contains(dry[0].Why, "would rescue") || !strings.Contains(dry[0].Why, "refs/fleet/rescue/t1/") || !exists(old) {
		t.Fatalf("dry run: %+v", dry[0])
	}
	got := f.rescueKept(context.Background(), "", items(), later, false, false, later)
	if got[0].Action != fleetapi.CleanupDeleted || exists(old) {
		t.Fatalf("pass: %+v", got[0])
	}
	if got[1].Action != fleetapi.CleanupKept || !strings.Contains(got[1].Why, "no task's") || !exists(stray) {
		t.Fatalf("a worktree no row names: %+v", got[1])
	}
	if got[2].Action != fleetapi.CleanupKept || !strings.Contains(got[2].Why, "task t2 is open or not ended for good (parked)") || !exists(parked) {
		t.Fatalf("a parked task's: %+v", got[2])
	}
	if s, want := steps(), []string{"dry " + old, "rescue " + old, "drop " + old}; !slices.Equal(s, want) {
		t.Fatalf("rescue steps = %q, want %q", s, want)
	}

	// Released by hand, the stray goes, rescued first.
	rel, err := f.ReleaseWorktrees(context.Background(), stray, true, later)
	if err != nil || len(rel) != 1 || rel[0].Result != agent.RescueRescued || rel[0].Ref == "" || exists(stray) {
		t.Fatalf("release: %+v %v", rel, err)
	}
	if s := steps()[3:]; len(s) != 2 || s[1] != "drop "+stray {
		t.Fatalf("release steps = %q", s)
	}
}

// fakeRescueHere answers the rescue script for worktrees under the shared
// code as for one with changes, without git: a drop removes the directory.
// It returns what it was asked: "<step> <path>".
func fakeRescueHere(t *testing.T, f *Fleet) func() []string {
	t.Helper()
	var mu sync.Mutex
	var steps []string
	f.rescueHere = func(ctx context.Context, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		path, task, step := args[0], args[1], args[2]
		steps = append(steps, step+" "+path)
		ref := "refs/fleet/rescue/" + task + "/1-abc1234"
		switch step {
		case "dry":
			return []byte("would-rescue\t" + ref + "\tuncommitted changes\t\n"), nil
		case "drop":
			if err := os.RemoveAll(path); err != nil {
				return nil, err
			}
			return []byte("removed\t\tremoved\t\n"), nil
		}
		return []byte("ready\t" + ref + "\tuncommitted changes\tm k\n"), nil
	}
	f.cleanIn = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) { return nil, nil }
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(steps) }
}

func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The scheduled pass, end to end: a stale worktree of a closed task with
// changes not committed is kept and said, never rescued or removed.
func TestTheScheduledPassNeverForcesAWorktree(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, _, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	rescueLocally(t, f)
	remote, repo := gitRepos(t)
	old := filepath.Join(f.cfg.Code, ".worktrees", "agent-01", "old")
	worktree(t, repo, old, "fleet/agent-01/old")
	put(t, old, "a.go", "package a // left behind\n")
	past := time.Now().Add(-30 * 24 * time.Hour)
	_ = filepath.Walk(old, func(p string, _ os.FileInfo, _ error) error { return os.Chtimes(p, past, past) })
	later := time.Now().Add(8 * 24 * time.Hour)
	f.Started, f.lastCleanup = later.Add(-time.Hour), time.Time{}
	f.scheduleCleanup(context.Background(), later)
	f.cleanWG.Wait()
	if !exists(old) {
		t.Fatal("the scheduled pass removed a worktree with work in it")
	}
	if refs := sh(t, remote, "git", "for-each-ref", "refs/fleet/"); refs != "" {
		t.Fatalf("the scheduled pass rescued: %q", refs)
	}
	if evs := eventsOf(t, f, "fleet.cleanup"); len(evs) != 1 || !strings.Contains(evs[0].Detail, "uncommitted changes in "+old) {
		t.Fatalf("not said kept: %+v", evs)
	}
}

// cleanup: {on_done: false} in fleet.yaml leaves a task's worktrees alone.
func TestOnDoneOffLeavesATasksWorktrees(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, boxes, _ := newSlots(t)
	off := false
	f.cfg.Cleanup.OnDone = &off
	rescueLocally(t, f)
	_, repo := gitRepos(t)
	dirty := filepath.Join(t.TempDir(), "repo.agent-01-dirty")
	worktree(t, repo, dirty, "fleet/agent-01/dirty")
	put(t, dirty, "a.go", "package a // half done\n")

	base := time.Now().Truncate(time.Second)
	b := boxes["agent-01"]
	b.transcript["s-agent-01"] = transcript
	b.wts = []agent.Worktree{{Path: dirty, Branch: "fleet/agent-01/dirty", Dirty: 1}}
	f.Tick(context.Background(), base.Add(-20*time.Minute))
	_ = f.Assign(context.Background(), "agent-01", "t1", "operator", "", base.Add(-10*time.Minute))
	_ = f.Done("agent-01", "t1", "done", "fleet/agent-01/dirty", "", base.Add(-time.Minute))
	f.Tick(context.Background(), base.Add(time.Minute))
	f.cleanWG.Wait()

	if !exists(dirty) {
		t.Fatal("removed with on_done off")
	}
	if rows, _ := f.db.TaskWorktrees("t1"); len(rows) != 0 {
		t.Fatalf("recorded with on_done off: %+v", rows)
	}
}

// A parked task's worktree, changes and ignored files and all, is there
// when it resumes: parking is no end, and the cleanup ticks between leave it.
func TestAParkedTasksWorktreeIsThereWhenItResumes(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout}]}]`)
	rescueLocally(t, f)
	ctx := context.Background()
	base := time.Now().Truncate(time.Second).Add(-time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, at(0)); err != nil {
		t.Fatal(err)
	}
	cart, checkout := planTask(t, f, "cart"), planTask(t, f, "checkout")
	cartT, _ := f.db.Task(cart.Task)
	coT, _ := f.db.Task(checkout.Task)
	blocked := coT.Agent
	if cartT.Agent == blocked {
		t.Fatalf("both tasks on %s", blocked)
	}

	_, repo := gitRepos(t)
	wt := filepath.Join(t.TempDir(), "shop.agent-checkout")
	worktree(t, repo, wt, "fleet/agent-03/checkout")
	put(t, wt, ".gitignore", "build/\n")
	put(t, wt, "a.go", "package a // half done\n")
	if err := os.MkdirAll(filepath.Join(wt, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, wt, "build/cache.bin", "warm\n")
	boxes[blocked].mu.Lock()
	boxes[blocked].wts = []agent.Worktree{{Path: wt, Branch: "fleet/agent-03/checkout", Dirty: 2, Created: at(1).Unix()}}
	boxes[blocked].mu.Unlock()

	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: blocked, On: "cart", Reason: "Reserve()"}, at(2)); err != nil {
		t.Fatal(err)
	}
	sid := "s-" + blocked
	boxes[blocked].transcript[sid] = strings.ReplaceAll(transcript, "s-agent-03", sid)
	if err := f.Park(ctx, fleetapi.ParkRequest{From: blocked, Handoff: "half written"}, at(3)); err != nil {
		t.Fatal(err)
	}
	f.Tick(ctx, at(4)) // rotates the parked agent
	boxes[blocked].mu.Lock()
	boxes[blocked].obs = healthy(blocked)
	boxes[blocked].obs.Sessions[0].SessionID = "s-fresh"
	boxes[blocked].mu.Unlock()
	f.Tick(ctx, at(5))
	f.cleanWG.Wait()
	if a, _ := f.db.SessionArchive(sid); a == "" {
		t.Fatal("the parked session was not archived")
	}
	f.retryWorktrees(ctx, at(6))
	f.cleanWG.Wait()

	merge(t, f, "cart", at(7))
	f.tickPlans(ctx, at(7))
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanWorking {
		t.Fatalf("not resumed: %+v", c)
	}
	if b, err := os.ReadFile(filepath.Join(wt, "a.go")); err != nil || string(b) != "package a // half done\n" {
		t.Fatalf("the parked work: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(wt, "build", "cache.bin")); err != nil || string(b) != "warm\n" {
		t.Fatalf("the ignored files: %q %v", b, err)
	}
	// Recorded, so it is known, but open: never removed while its task is.
	if rows, _ := f.db.TaskWorktrees(checkout.Task); len(rows) != 1 || rows[0].State != ledger.WorktreeOpen || !rows[0].Removed.IsZero() {
		t.Fatalf("rows: %+v", rows)
	}
	if rows, _ := f.db.PendingWorktrees(""); len(rows) != 0 {
		t.Fatalf("to remove: %+v", rows)
	}
}

// Only a task's end for good removes its worktrees: a session rotated
// stale, crashed or otherwise leaves them, alert's word kept.
func TestOnlyAFinalOutcomeRemovesATasksWorktrees(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	for _, tc := range []struct {
		outcome string
		removed bool
	}{
		{"done", true}, {"cancelled", true}, {"merged", true},
		{"parked", false}, {"stale", false}, {"crashed", false}, {"rotated", false}, {"superseded", false}, {"undelivered", false},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			f, _, _ := newSlots(t)
			rescueLocally(t, f)
			_, repo := gitRepos(t)
			wt := filepath.Join(t.TempDir(), "repo.agent-01-x")
			worktree(t, repo, wt, "fleet/agent-01/x")
			put(t, wt, "a.go", "package a // half done\n")
			now := time.Now().Add(2 * time.Second).Truncate(time.Second)
			if err := f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*time.Minute)); err != nil {
				t.Fatal(err)
			}
			_ = f.db.CloseTask("t1", now.Add(-time.Minute), tc.outcome, "fleet/agent-01/x", "")
			m := &archive.Manifest{Started: now.Add(-10 * time.Minute), Worktrees: []agent.Worktree{{Path: wt, Branch: "fleet/agent-01/x", Dirty: 1}}}
			f.taskEnded(context.Background(), "agent-01", "t1", m, now)
			f.cleanWG.Wait()
			if exists(wt) == tc.removed {
				t.Fatalf("there: %v, want removed: %v", exists(wt), tc.removed)
			}
		})
	}
}

// Between the rescue and the drop the ledger is read again: a task reopened
// meanwhile, another open task on its branch, or a slot's session in it
// keeps the worktree, its rescue ref kept too.
func TestTheDropRechecksTheTask(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	for _, tc := range []struct {
		name    string
		between func(f *Fleet)
		using   string
		why     string
	}{
		{name: "reopened", why: "task t1 is open", between: func(f *Fleet) { _ = f.db.OpenTask("t1", "agent-01", "operator", time.Now()) }},
		{name: "another open task on its branch", why: "open task t2 names its branch", between: func(f *Fleet) {
			_ = f.db.OpenTask("t2", "agent-01:2", "operator", time.Now())
			_ = f.db.CloseTask("t2", time.Now(), "done", "fleet/agent-01/x", "")
			_ = f.db.OpenTask("t2", "agent-01:2", "operator", time.Now())
		}},
		{name: "an open task's snapshot on its branch", why: "open task t3 names its branch", between: func(f *Fleet) {
			_ = f.db.OpenTask("t3", "agent-01:2", "operator", time.Now())
			_, _ = f.db.AddSnapshot(ledger.Snapshot{Task: "t3", Agent: "agent-01:2", Repo: "repo", Branch: "fleet/agent-01/x", Base: "main", Ref: "refs/x", At: time.Now()})
		}},
		{name: "a session in it", using: "2", why: "slot 2's session works in it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _ := newSlots(t)
			rescueLocally(t, f)
			in := f.cleanIn
			f.cleanIn = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
				if script == agent.SessionUsingScript {
					return []byte(tc.using), nil
				}
				out, err := in(ctx, worker, script, args...)
				if script == agent.RescueScript && args[2] == "rescue" && tc.between != nil {
					tc.between(f)
				}
				return out, err
			}
			_, repo := gitRepos(t)
			wt := filepath.Join(t.TempDir(), "repo.agent-01-x")
			worktree(t, repo, wt, "fleet/agent-01/x")
			put(t, wt, "a.go", "package a // half done\n")
			now := time.Now().Add(2 * time.Second).Truncate(time.Second)
			_ = f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*time.Minute))
			_ = f.db.CloseTask("t1", now.Add(-time.Minute), "done", "fleet/agent-01/x", "")
			_, _ = f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t1", Agent: "agent-01", Path: wt, Branch: "fleet/agent-01/x", Recorded: now})
			rows, _ := f.db.PendingWorktrees("")
			f.removeTaskWorktree(context.Background(), rows[0], now)
			if !exists(wt) {
				t.Fatal("removed")
			}
			rows, _ = f.db.TaskWorktrees("t1")
			if rows[0].State != ledger.WorktreeLeft || !rows[0].Removed.IsZero() || !strings.Contains(rows[0].Why, tc.why) {
				t.Fatalf("row: %+v", rows[0])
			}
		})
	}
}

// A rescue that leaves files out keeps the worktree for review: you are
// told what, once, and it is not tried again.
func TestARescueThatLeavesFilesOutIsKeptForReview(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, _, out := newSlots(t)
	rescueLocally(t, f)
	_, repo := gitRepos(t)
	wt := filepath.Join(t.TempDir(), "repo.agent-01-x")
	worktree(t, repo, wt, "fleet/agent-01/x")
	put(t, wt, "a.go", "package a // half done\n")
	put(t, wt, ".env", "TOKEN=not-a-real-one\n")
	now := time.Now().Add(2 * time.Second).Truncate(time.Second)
	_ = f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*time.Minute))
	_ = f.db.CloseTask("t1", now.Add(-time.Minute), "done", "fleet/agent-01/x", "")
	m := &archive.Manifest{Started: now.Add(-10 * time.Minute), Worktrees: []agent.Worktree{{Path: wt, Branch: "fleet/agent-01/x", Dirty: 2}}}
	f.taskEnded(context.Background(), "agent-01", "t1", m, now)
	f.cleanWG.Wait()
	f.retryWorktrees(context.Background(), now.Add(time.Minute))
	f.cleanWG.Wait()
	if !exists(wt) || !exists(filepath.Join(wt, ".env")) {
		t.Fatal("removed with a file left out of its rescue")
	}
	rows, _ := f.db.TaskWorktrees("t1")
	if len(rows) != 1 || rows[0].State != ledger.WorktreePendingReview || !strings.HasPrefix(rows[0].RescuedRef, "refs/fleet/rescue/t1/") {
		t.Fatalf("rows: %+v", rows)
	}
	if n := len(eventsOf(t, f, "fleet.worktree.rescue_review")); n != 1 {
		t.Fatalf("%d review events, want 1", n)
	}
	out.mu.Lock()
	told := strings.Join(out.alerts, "\n")
	out.mu.Unlock()
	if !strings.Contains(told, ".env") || !strings.Contains(told, wt) {
		t.Fatalf("alerts: %q", told)
	}
}

// A worktree kept for review is never removed on its own: fleetctl cleanup
// rescues it again only when it changed, and release closes its row, or,
// with --drop, rescues it a last time and removes it. A row whose worktree
// is gone closes on the next pass.
func TestAWorktreeKeptForReviewGoesOnlyWhenReleased(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, _, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	rescueLocally(t, f)
	remote, repo := gitRepos(t)
	dir := filepath.Join(f.cfg.Code, ".worktrees", "agent-01")
	wt, other := filepath.Join(dir, "x"), filepath.Join(dir, "y")
	worktree(t, repo, wt, "fleet/agent-01/x")
	worktree(t, repo, other, "fleet/agent-01/y")
	put(t, wt, "a.go", "package a // half done\n")
	put(t, wt, ".env", "TOKEN=not-a-real-one\n")
	now := time.Now().Add(2 * time.Second).Truncate(time.Second)
	_ = f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*time.Minute))
	_ = f.db.CloseTask("t1", now.Add(-time.Minute), "done", "fleet/agent-01/x", "")
	for _, p := range []string{wt, other} {
		_, _ = f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t1", Agent: "agent-01", Path: p, Recorded: now})
	}
	rows, _ := f.db.PendingWorktrees("")
	f.removeTaskWorktree(context.Background(), rows[0], now)
	if r, _ := f.db.WorktreeAt(wt); r == nil || r.State != ledger.WorktreePendingReview || r.RescueKey == "" {
		t.Fatalf("row: %+v", r)
	}
	countRefs := func() int {
		return len(strings.Fields(sh(t, remote, "git", "for-each-ref", "--format=%(refname)", "refs/fleet/rescue/t1/")))
	}
	item := func() []fleetapi.CleanupItem {
		return []fleetapi.CleanupItem{{Path: wt, Action: fleetapi.CleanupKept, Why: "uncommitted changes in " + wt}}
	}
	later := now.Add(time.Hour)
	for range 2 {
		got := f.rescueKept(context.Background(), "", item(), later, false, false, later)
		if got[0].Action != fleetapi.CleanupKept || !exists(wt) || !strings.Contains(got[0].Why, "kept for review") {
			t.Fatalf("pass: %+v", got)
		}
	}
	if n := countRefs(); n != 1 {
		t.Fatalf("%d rescue refs after two passes over an unchanged worktree, want 1", n)
	}
	put(t, wt, "a.go", "package a // more\n")
	again := f.rescueKept(context.Background(), "", item(), later, false, false, later)
	if n := countRefs(); n != 2 || !exists(wt) {
		t.Fatalf("%d rescue refs after it changed, want 2 (there: %v): %+v", n, exists(wt), again)
	}

	// The other's worktree is gone: its row closes; review's stays.
	sh(t, repo, "git", "worktree", "unlock", other)
	sh(t, repo, "git", "worktree", "remove", other)
	_ = f.db.WorktreeLeave("t1", other, "in use")
	f.closeGone(context.Background(), later)
	if r, _ := f.db.WorktreeAt(other); r != nil {
		t.Fatalf("a gone worktree's row is open: %+v", r)
	}
	if r, _ := f.db.WorktreeAt(wt); r == nil {
		t.Fatal("review's row closed")
	}

	rel, err := f.ReleaseWorktrees(context.Background(), "t1", true, later)
	if err != nil || len(rel) != 1 || rel[0].Result != agent.RescueRescued || exists(wt) {
		t.Fatalf("release --drop: %+v %v", rel, err)
	}
	if r, _ := f.db.WorktreeAt(wt); r != nil {
		t.Fatalf("row open after release: %+v", r)
	}
	if _, err := f.ReleaseWorktrees(context.Background(), "t1", false, later); !errors.Is(err, ErrNoTask) {
		t.Fatalf("release again: %v", err)
	}
}

// Released without --drop, a worktree stays where it is, its row closed.
func TestReleaseLeavesTheWorktree(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	_, repo := gitRepos(t)
	wt := filepath.Join(t.TempDir(), "repo.agent-01-x")
	worktree(t, repo, wt, "fleet/agent-01/x")
	now := time.Now()
	_, _ = f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t1", Agent: "agent-01", Path: wt, Recorded: now})
	_ = f.db.WorktreeReview("t1", wt, "refs/fleet/rescue/t1/1-abc1234", "kept for review: .env", "")
	rel, err := f.ReleaseWorktrees(context.Background(), wt, false, now)
	if err != nil || len(rel) != 1 || rel[0].Result != "released" || !exists(wt) {
		t.Fatalf("release: %+v %v", rel, err)
	}
	rows, _ := f.db.TaskWorktrees("t1")
	if rows[0].State != ledger.WorktreeReleased || rows[0].Removed.IsZero() {
		t.Fatalf("row: %+v", rows[0])
	}
}

// A rotation's worktrees of no ended task go only by the guarded rescue: a
// clean one with nothing anywhere else goes; one with a repository in an
// ignored directory holding commits of its own, one a parked task's row
// names, and one on a parked task's branch stay.
func TestARotationRemovesNoWorktreeATaskMayWant(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, _, _ := newSlots(t)
	rescueLocally(t, f)
	_, repo := gitRepos(t)
	dir := t.TempDir()
	free, nested, row, parked := filepath.Join(dir, "repo.agent-01-free"), filepath.Join(dir, "repo.agent-01-nested"),
		filepath.Join(dir, "repo.agent-01-row"), filepath.Join(dir, "repo.agent-01-parked")
	for _, p := range []string{free, nested, row, parked} {
		worktree(t, repo, p, "fleet/agent-01/"+filepath.Base(p)[len("repo.agent-01-"):])
	}
	put(t, nested, ".gitignore", "vendor/\n")
	sh(t, nested, "git", "add", "-A")
	sh(t, nested, "git", "commit", "-qm", "ignore vendor")
	sh(t, nested, "git", "push", "-q", "origin", "fleet/agent-01/nested")
	lib := filepath.Join(nested, "vendor", "lib")
	sh(t, nested, "git", "init", "-q", lib)
	put(t, lib, "x.go", "package x\n")
	sh(t, lib, "git", "add", "-A")
	sh(t, lib, "git", "commit", "-qm", "local only")

	now := time.Now().Add(2 * time.Second).Truncate(time.Second)
	_ = f.db.OpenTask("t0", "agent-01", "operator", now.Add(-2*time.Hour))
	_ = f.db.CloseTask("t0", now.Add(-90*time.Minute), "parked", "fleet/agent-01/parked", "")
	if _, err := f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t0", Agent: "agent-01", Path: row, Branch: "fleet/agent-01/row",
		Recorded: now.Add(-90 * time.Minute), State: ledger.WorktreeOpen}); err != nil {
		t.Fatal(err)
	}
	_ = f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*time.Minute))
	_ = f.db.CloseTask("t1", now.Add(-time.Minute), "done", "", "")
	made := now.Add(-30 * time.Minute).Unix()
	var wts []agent.Worktree
	for _, p := range []string{free, nested, row, parked} {
		wts = append(wts, agent.Worktree{Path: p, Branch: "fleet/agent-01/" + filepath.Base(p)[len("repo.agent-01-"):], Created: made})
	}
	m := &archive.Manifest{Started: now.Add(-10 * time.Minute), Worktrees: wts}
	f.taskEnded(context.Background(), "agent-01", "t1", m, now)
	f.cleanWG.Wait()

	if exists(free) {
		t.Error("the free worktree is still there")
	}
	for _, p := range []string{nested, row, parked} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
	if sh(t, lib, "git", "log", "--format=%s", "-1") != "local only" {
		t.Error("the nested repository's commit is gone")
	}
}
