package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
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

// rescueLocally runs the rescue script here, for a container's worktrees too.
func rescueLocally(f *Fleet) {
	in := f.cleanIn
	f.cleanIn = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
		if script == agent.RescueScript {
			return rescueHere(ctx, args...)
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
// under the shared code, is pushed, then removed. A sibling slot's is not
// touched.
func TestATasksWorktreesAreRescuedAndRemovedWhenItEnds(t *testing.T) {
	f, boxes, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	rescueLocally(f)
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
	if refs[clean] != "" || !strings.HasPrefix(refs[dirty], "refs/fleet/rescue/t1/") || refs[unpushed] != "refs/heads/fleet/agent-01/unpushed" {
		t.Errorf("refs: %v", refs)
	}
	sh(t, remote, "git", "rev-parse", "--verify", refs[dirty])
	if got := sh(t, remote, "git", "rev-parse", "fleet/agent-01/unpushed"); got != head {
		t.Errorf("remote branch at %s, want %s", got, head)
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
	f, boxes, _ := newSlots(t)
	rescueLocally(f)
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
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ended := []ledger.Task{
		{ID: "t1", Branch: "fleet/agent-01/x", Assigned: at(0), Closed: at(10)},
		{ID: "t2", Assigned: at(20), Closed: at(30)},
	}
	for _, tc := range []struct {
		name string
		w    agent.Worktree
		sib  []ledger.Task
		want string
	}{
		{name: "its branch", w: agent.Worktree{Branch: "fleet/agent-01/x"}, want: "t1"},
		{name: "made while open", w: agent.Worktree{Created: at(25).Unix()}, want: "t2"},
		{name: "made between tasks", w: agent.Worktree{Created: at(15).Unix()}},
		{name: "no time, no branch", w: agent.Worktree{Branch: "fleet/agent-01/y"}},
		{name: "a sibling works in it", w: agent.Worktree{Branch: "fleet/agent-01/x", UsedBySlot: 2}},
		{name: "a sibling's task was open too", w: agent.Worktree{Created: at(25).Unix()}, sib: []ledger.Task{{ID: "s1", Assigned: at(22)}}},
		{name: "before the sibling's task", w: agent.Worktree{Created: at(21).Unix()}, sib: []ledger.Task{{ID: "s1", Assigned: at(22)}}, want: "t2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := taskOfWorktree(tc.w, ended, tc.sib, at(40))
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("got %q %v, want %q", got, ok, tc.want)
			}
		})
	}
}

// The daily pass's backlog: a stale worktree kept for its work is rescued,
// then removed; a dry run says so and touches nothing.
func TestTheDailyPassRescuesTheBacklog(t *testing.T) {
	f, _, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	remote, repo := gitRepos(t)
	old := filepath.Join(f.cfg.Code, ".worktrees", "agent-01", "old")
	worktree(t, repo, old, "fleet/agent-01/old")
	put(t, old, "a.go", "package a // left behind\n")
	item := func() []fleetapi.CleanupItem {
		return []fleetapi.CleanupItem{{Path: old, Action: fleetapi.CleanupKept, Bytes: 4096, Why: "uncommitted changes in " + old}}
	}
	later := time.Now().Add(time.Hour)

	dry := f.rescueKept(context.Background(), "", item(), later, true, later)
	if dry[0].Action != fleetapi.CleanupWould || !strings.Contains(dry[0].Why, "would rescue") || !strings.Contains(dry[0].Why, "refs/fleet/rescue/backlog/old") {
		t.Fatalf("dry run: %+v", dry)
	}
	if !exists(old) {
		t.Fatal("the dry run removed it")
	}
	got := f.rescueKept(context.Background(), "", item(), later, false, later)
	if got[0].Action != fleetapi.CleanupDeleted || exists(old) {
		t.Fatalf("pass: %+v", got)
	}
	sh(t, remote, "git", "rev-parse", "--verify", "refs/fleet/rescue/backlog/old")
}

// cleanup: {on_done: false} in fleet.yaml leaves a task's worktrees alone.
func TestOnDoneOffLeavesATasksWorktrees(t *testing.T) {
	f, boxes, _ := newSlots(t)
	off := false
	f.cfg.Cleanup.OnDone = &off
	rescueLocally(f)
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
