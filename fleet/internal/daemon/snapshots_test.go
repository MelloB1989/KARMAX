package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// snapRig is a shared repo app under a temp code dir, with agent-03's worktree on
// fleet/agent-03/x named by its session's transcript, and the snapshot script run here.
type snapRig struct {
	f        *Fleet
	code, wt string
}

func newSnapRig(t *testing.T) *snapRig {
	t.Helper()
	f, _, _ := newFleet(t)
	r := &snapRig{f: f, code: t.TempDir()}
	f.cfg.Code = r.code
	f.cfg.Snapshots.MaxFileBytes = 100
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "dev", "GIT_AUTHOR_EMAIL": "dev@example.com",
		"GIT_COMMITTER_NAME": "dev", "GIT_COMMITTER_EMAIL": "dev@example.com", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1"} {
		t.Setenv(k, v)
	}
	repo := filepath.Join(r.code, "app")
	r.wt = filepath.Join(r.code, ".worktrees", "agent-03", "x")
	writeSnapFile(t, filepath.Join(repo, "main.go"), "package main\n\nfunc main() {}\n")
	writeSnapFile(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	snapGit(t, repo, "init", "-q", "-b", "main")
	snapGit(t, repo, "add", "-A")
	snapGit(t, repo, "commit", "-q", "-m", "start")
	snapGit(t, repo, "worktree", "add", "-q", "-b", "fleet/agent-03/x", r.wt)

	home, work := t.TempDir(), t.TempDir()
	writeSnapFile(t, filepath.Join(work, ".fleet", "current"), "s1\n")
	writeSnapFile(t, filepath.Join(home, ".claude", "projects", "-work", "s1.jsonl"), `{"cmd":"cd `+r.wt+` && go test"}`+"\n")
	f.snaps.in = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+home, "FLEET_WORK="+work)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	}
	if err := f.db.OpenTask("T1", "agent-03", "karmax", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetTaskRepo("T1", "app"); err != nil {
		t.Fatal(err)
	}
	return r
}

func writeSnapFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func snapGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A snapshot records a worktree's uncommitted changes, untracked files too but not big ones, as a ref in the shared repo, touching neither the index nor the worktree.
func TestSnapshotRecordsUncommittedChangesAsARef(t *testing.T) {
	r := newSnapRig(t)
	ctx := context.Background()
	r.f.takeSnapshots(ctx, t0)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("a clean worktree was snapshotted: %+v", s)
	}
	writeSnapFile(t, filepath.Join(r.wt, "main.go"), "package main\n\nfunc main() { run() }\n")
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n\nfunc run() {}\n")
	writeSnapFile(t, filepath.Join(r.wt, "big.txt"), strings.Repeat("x", 500))
	writeSnapFile(t, filepath.Join(r.wt, "debug.log"), "ignored\n")
	status := snapGit(t, r.wt, "status", "--porcelain")

	r.f.takeSnapshots(ctx, t0.Add(5*time.Minute))
	snaps, err := r.f.db.Snapshots("T1")
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots %+v, %v", snaps, err)
	}
	s := snaps[0]
	if s.Ref != "refs/fleet/snap/T1/1" || s.Branch != "fleet/agent-03/x" || s.Base != "main" || s.Agent != "agent-03" || s.Repo != "app" {
		t.Fatalf("snapshot %+v", s)
	}
	if s.Files != 2 || s.Added != 4 || s.Deleted != 1 {
		t.Fatalf("stats %d files +%d -%d, want 2 +4 -1", s.Files, s.Added, s.Deleted)
	}
	repo := filepath.Join(r.code, "app")
	if files := snapGit(t, repo, "diff", "--name-only", s.Ref+"^", s.Ref); files != "main.go\nrun.go" {
		t.Fatalf("snapshot holds %q", files)
	}
	blob := snapGit(t, r.wt, "hash-object", "big.txt")
	if exec.Command("git", "-C", repo, "cat-file", "-e", blob).Run() == nil {
		t.Fatal("the big file was written to the shared repo")
	}
	if head := snapGit(t, repo, "rev-parse", s.Ref+"^"); head != s.Head {
		t.Fatalf("snapshot's parent %s, head %s", head, s.Head)
	}
	if got := snapGit(t, r.wt, "status", "--porcelain"); got != status {
		t.Fatalf("status changed:\n%s\nwas:\n%s", got, status)
	}

	r.f.takeSnapshots(ctx, t0.Add(10*time.Minute))
	if snaps, _ := r.f.db.Snapshots("T1"); len(snaps) != 1 {
		t.Fatalf("an unchanged worktree was snapshotted again: %d", len(snaps))
	}
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n\nfunc run() { println() }\n")
	r.f.takeSnapshots(ctx, t0.Add(15*time.Minute))
	if snaps, _ := r.f.db.Snapshots("T1"); len(snaps) != 2 || snaps[1].Ref != "refs/fleet/snap/T1/2" {
		t.Fatalf("second snapshot: %+v", snaps)
	}
}

// A worktree the session never named is not snapshotted.
func TestSnapshotSkipsAWorktreeTheSessionNeverNamed(t *testing.T) {
	r := newSnapRig(t)
	other := filepath.Join(r.code, ".worktrees", "agent-03", "y")
	snapGit(t, filepath.Join(r.code, "app"), "worktree", "add", "-q", "-b", "fleet/agent-03/y", other)
	writeSnapFile(t, filepath.Join(other, "new.go"), "package main\n")
	r.f.takeSnapshots(context.Background(), t0)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("snapshotted %+v", s)
	}
}

// Once a task closes, its snapshots older than keep are forgotten and their refs deleted.
func TestClosedTasksOldSnapshotsAndRefsAreDropped(t *testing.T) {
	r := newSnapRig(t)
	ctx := context.Background()
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n")
	r.f.takeSnapshots(ctx, t0)
	repo := filepath.Join(r.code, "app")
	if snapGit(t, repo, "for-each-ref", "refs/fleet/snap/") == "" {
		t.Fatal("no snapshot ref")
	}
	later := t0.Add(r.f.cfg.Snapshots.Keep + time.Hour)
	r.f.dropSnapshots(ctx, later)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 1 {
		t.Fatalf("an open task's snapshots were dropped: %+v", s)
	}
	if err := r.f.db.CloseTask("T1", t0.Add(time.Hour), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	r.f.dropSnapshots(ctx, t0.Add(2*time.Hour))
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 1 {
		t.Fatalf("snapshots younger than keep were dropped: %+v", s)
	}
	r.f.dropSnapshots(ctx, later)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("left %+v", s)
	}
	if refs := snapGit(t, repo, "for-each-ref", "refs/fleet/snap/"); refs != "" {
		t.Fatalf("refs left: %s", refs)
	}
}

// A branch, a snapshot and a commit each diff and parse, with the branch's commits and the task's snapshots.
func TestDiffOfBranchSnapshotAndCommit(t *testing.T) {
	r := newSnapRig(t)
	ctx := context.Background()
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n\nfunc run() {}\n")
	snapGit(t, r.wt, "add", "run.go")
	snapGit(t, r.wt, "commit", "-q", "-m", "add run")
	sha := snapGit(t, r.wt, "rev-parse", "HEAD")
	writeSnapFile(t, filepath.Join(r.wt, "main.go"), "package main\n\nfunc main() { run() }\n")
	r.f.takeSnapshots(ctx, t0)

	d, err := r.f.Diff(ctx, fleetapi.DiffQuery{Task: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Path != "run.go" || d.Files[0].Status != fleetapi.DiffAdded || len(d.Files[0].Hunks) != 1 {
		t.Fatalf("branch diff %+v", d.Files)
	}
	if len(d.Commits) != 1 || d.Commits[0].Hash != sha || d.Commits[0].Subject != "add run" || d.Commits[0].Author != "dev" || d.Commits[0].Added != 3 {
		t.Fatalf("commits %+v", d.Commits)
	}
	if len(d.Snapshots) != 1 || d.Snapshots[0].N != 1 || d.Snapshots[0].Head != sha {
		t.Fatalf("snapshots %+v", d.Snapshots)
	}

	d, err = r.f.Diff(ctx, fleetapi.DiffQuery{Task: "T1", Snapshot: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Path != "main.go" || d.Files[0].Added != 1 || d.Files[0].Deleted != 1 {
		t.Fatalf("snapshot diff %+v", d.Files)
	}

	d, err = r.f.Diff(ctx, fleetapi.DiffQuery{Task: "T1", Commit: sha[:8], Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Path != "run.go" || d.Files[0].Hunks != nil {
		t.Fatalf("commit diff --stat %+v", d.Files)
	}

	tl, err := r.f.Timeline(ctx, "T1")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range tl.Items {
		kinds = append(kinds, it.Kind)
	}
	if strings.Join(kinds, " ") != "base commit snapshot" {
		t.Fatalf("timeline %v", kinds)
	}

	for _, q := range []fleetapi.DiffQuery{{Task: "T1", Snapshot: 1, Commit: sha}, {Task: "T1", Commit: "--output=x"}, {Task: "T1", Snapshot: -1}} {
		if _, err := r.f.Diff(ctx, q); !errors.Is(err, ErrBadInput) {
			t.Fatalf("%+v: %v, want bad input", q, err)
		}
	}
	for _, q := range []fleetapi.DiffQuery{{Task: "T9"}, {Task: "T1", Snapshot: 7}, {Task: "T1", Commit: "deadbeef"}} {
		if _, err := r.f.Diff(ctx, q); !errors.Is(err, ErrNoTask) {
			t.Fatalf("%+v: %v, want no task", q, err)
		}
	}
}

// A diff past its cap is cut on a file boundary and marked truncated.
func TestDiffIsTruncatedAtItsCap(t *testing.T) {
	r := newSnapRig(t)
	for _, n := range []string{"a", "b", "c"} {
		writeSnapFile(t, filepath.Join(r.wt, n+".txt"), strings.Repeat(n+" line\n", 40))
	}
	snapGit(t, r.wt, "add", "-A")
	snapGit(t, r.wt, "commit", "-q", "-m", "three files")
	if err := r.f.db.CloseTask("T1", t0, "done", "fleet/agent-03/x", ""); err != nil {
		t.Fatal(err)
	}
	r.f.snaps.maxDiff = 400
	d, err := r.f.Diff(context.Background(), fleetapi.DiffQuery{Task: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Truncated || len(d.Files) == 0 || len(d.Files) >= 3 {
		t.Fatalf("truncated %v with %d files", d.Truncated, len(d.Files))
	}
	r.f.snaps.maxDiff = 0
	if d, _ = r.f.Diff(context.Background(), fleetapi.DiffQuery{Task: "T1", Path: "b.txt"}); d.Truncated || len(d.Files) != 1 || d.Files[0].Path != "b.txt" {
		t.Fatalf("path diff %+v", d.Files)
	}
}

// The tick takes a pass once every snapshots.every, and none when snapshots are off.
func TestTheTickSnapshotsOnceEveryInterval(t *testing.T) {
	r := newSnapRig(t)
	ctx := context.Background()
	count := func() int { s, _ := r.f.db.Snapshots("T1"); return len(s) }
	writeSnapFile(t, filepath.Join(r.wt, "a.go"), "package main\n")
	r.f.tickSnapshots(ctx, t0)
	r.f.snaps.wg.Wait()
	writeSnapFile(t, filepath.Join(r.wt, "b.go"), "package main\n")
	r.f.tickSnapshots(ctx, t0.Add(time.Minute))
	r.f.snaps.wg.Wait()
	if n := count(); n != 1 {
		t.Fatalf("%d snapshots a minute apart, want 1", n)
	}
	off := false
	r.f.cfg.Snapshots.Enabled = &off
	r.f.tickSnapshots(ctx, t0.Add(time.Hour))
	r.f.snaps.wg.Wait()
	if n := count(); n != 1 {
		t.Fatalf("%d snapshots with snapshots off, want 1", n)
	}
	r.f.cfg.Snapshots.Enabled = nil
	r.f.tickSnapshots(ctx, t0.Add(time.Hour))
	r.f.snaps.wg.Wait()
	if n := count(); n != 2 {
		t.Fatalf("%d snapshots after the interval, want 2", n)
	}
}
