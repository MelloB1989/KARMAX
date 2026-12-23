package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// snapRig is a shared repo app under a temp code dir, with agent-03's worktree on
// fleet/agent-03/x named by its session's transcript, and the snapshot script run here.
type snapRig struct {
	f                    *Fleet
	code, wt, work, hdir string
}

func newSnapRig(t *testing.T) *snapRig {
	t.Helper()
	f, _, _ := newFleet(t)
	r := &snapRig{f: f, code: t.TempDir()}
	f.cfg.Code = r.code
	f.cfg.Snapshots.MaxFileBytes = 100
	repo := filepath.Join(r.code, "app")
	r.wt = filepath.Join(r.code, ".worktrees", "agent-03", "x")
	writeSnapFile(t, filepath.Join(repo, "main.go"), "package main\n\nfunc main() {}\n")
	writeSnapFile(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	snapGit(t, repo, "init", "-q", "-b", "main")
	snapGit(t, repo, "add", "-A")
	snapGit(t, repo, "commit", "-q", "-m", "start")
	snapGit(t, repo, "worktree", "add", "-q", "-b", "fleet/agent-03/x", r.wt)

	home, work := t.TempDir(), t.TempDir()
	r.hdir, r.work = home, work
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	repo := filepath.Join(r.code, "app")
	snapSha := snapGit(t, repo, "rev-parse", "refs/fleet/snap/T1/1")
	if d, err = r.f.Diff(ctx, fleetapi.DiffQuery{Task: "T1", Commit: snapSha}); err != nil || len(d.Files) != 1 || d.Files[0].Path != "main.go" {
		t.Fatalf("a snapshot's commit: %+v, %v", d, err)
	}
	baseSha := snapGit(t, repo, "rev-parse", "main")
	otherSha := snapGit(t, repo, "commit-tree", "-p", "main", "-m", "elsewhere", "main^{tree}")
	for _, q := range []fleetapi.DiffQuery{{Task: "T9"}, {Task: "T1", Snapshot: 7}, {Task: "T1", Commit: "deadbeef"},
		{Task: "T1", Commit: baseSha}, {Task: "T1", Commit: otherSha}} {
		if _, err := r.f.Diff(ctx, q); !errors.Is(err, ErrNoTask) {
			t.Fatalf("%+v: %v, want no task", q, err)
		}
	}
}

// A diff past its cap is cut on a file boundary and marked truncated.
func TestDiffIsTruncatedAtItsCap(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// refFiles is every path in a snapshot's tree.
func refFiles(t *testing.T, repo, ref string) []string {
	t.Helper()
	return strings.Fields(snapGit(t, repo, "ls-tree", "-r", "--name-only", ref))
}

// Secrets never reach a snapshot: a staged .env, an untracked key, a denied
// directory; a tracked file the deny-list names keeps its committed text, and
// a big file already staged is left out too.
func TestSnapshotLeavesOutDeniedAndBigFilesEvenWhenStaged(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	repo := filepath.Join(r.code, "app")
	writeSnapFile(t, filepath.Join(r.wt, ".env.example"), "KEY=\n")
	snapGit(t, r.wt, "add", ".env.example")
	snapGit(t, r.wt, "commit", "-q", "-m", "example env")
	writeSnapFile(t, filepath.Join(r.wt, ".env.example"), "KEY=changed\n")
	writeSnapFile(t, filepath.Join(r.wt, ".env"), "KEY=secret\n")
	writeSnapFile(t, filepath.Join(r.wt, "big.bin"), strings.Repeat("x", 500))
	snapGit(t, r.wt, "add", ".env", ".env.example", "big.bin")
	writeSnapFile(t, filepath.Join(r.wt, "id_ed25519"), "private\n")
	writeSnapFile(t, filepath.Join(r.wt, "deploy", ".ssh", "config"), "Host build-1\n")
	writeSnapFile(t, filepath.Join(r.wt, "sub", "server.pem"), "cert\n")
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n")
	r.f.takeSnapshots(context.Background(), t0)
	snaps, _ := r.f.db.Snapshots("T1")
	if len(snaps) != 1 {
		t.Fatalf("snapshots %+v", snaps)
	}
	files := refFiles(t, repo, snaps[0].Ref)
	if strings.Join(files, " ") != ".env.example .gitignore main.go run.go" {
		t.Fatalf("snapshot holds %v", files)
	}
	if got := snapGit(t, repo, "show", snaps[0].Ref+":.env.example"); got != "KEY=" {
		t.Fatalf(".env.example in the snapshot is %q, want the committed text", got)
	}
	blob := snapGit(t, r.wt, "hash-object", "id_ed25519")
	if exec.Command("git", "-C", repo, "cat-file", "-e", blob).Run() == nil {
		t.Fatal("the untracked key was written to the shared repo")
	}
	if got := snapGit(t, r.wt, "diff", "--cached", "--name-only"); got != ".env\n.env.example\nbig.bin" {
		t.Fatalf("the real index changed: %q", got)
	}
}

// A size probe that errors (an old git rejecting a format, say) skips the snapshot; it is never taken unfiltered.
func TestSnapshotFailsClosedWhenTheSizeProbeFails(t *testing.T) {
	// Not parallel: t.Setenv.
	r := newSnapRig(t)
	repo := filepath.Join(r.code, "app")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\nfor a; do case $a in cat-file | --format=*) echo \"fatal: bad format\" >&2; exit 128 ;; esac; done\nexec " + real + ` "$@"` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeSnapFile(t, filepath.Join(r.wt, "big.bin"), strings.Repeat("x", 500))
	snapGit(t, r.wt, "add", "big.bin")
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n")
	r.f.takeSnapshots(context.Background(), t0)
	if snaps, _ := r.f.db.Snapshots("T1"); len(snaps) != 0 {
		t.Fatalf("a snapshot was taken with the size probe failing: %+v", snaps)
	}
	if refs := snapGit(t, repo, "for-each-ref", "refs/fleet/snap"); refs != "" {
		t.Fatalf("refs written: %s", refs)
	}
}

// The deny-list is gitignore-ish: anywhere unless rooted, and everything under a match.
func TestDenySpecs(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{".env*": "**/.env* **/.env*/**", ".ssh/": "**/.ssh **/.ssh/**", "/secrets.json": "secrets.json secrets.json/**",
		"/conf/": "conf conf/**", " ": "", ":(top)x": ""} {
		if got := strings.Join(denySpecs(in), " "); got != want {
			t.Errorf("denySpecs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRefNames(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{"T1": true, "a.b-c_d": true, "a..b": false, "x.lock": false, "a.": false, "a@{b": false, ".hidden": false, "a b": false} {
		if got := validTaskRef(id); got != want {
			t.Errorf("validTaskRef(%q) = %v, want %v", id, got, want)
		}
	}
	for b, want := range map[string]bool{"fleet/agent-01/x": true, "HEAD": true, "a//b": false, "a/.b": false, "a/b.lock": false, "a/": false, "a~1": false} {
		if got := validRefName(b); got != want {
			t.Errorf("validRefName(%q) = %v, want %v", b, got, want)
		}
	}
}

// Deny matching ignores case and reaches into a denied directory.
func TestSnapshotDenyIsCaseInsensitiveAndDeep(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	repo := filepath.Join(r.code, "app")
	for _, p := range []string{".ENV", "ID_RSA", ".SSH/config", ".env.d/prod", ".envs/x", "id_dir/secret", "run.go"} {
		writeSnapFile(t, filepath.Join(r.wt, p), "x\n")
	}
	r.f.cfg.Snapshots.Deny = []string{".env*", "id_*", ".ssh/"}
	r.f.takeSnapshots(context.Background(), t0)
	snaps, _ := r.f.db.Snapshots("T1")
	if len(snaps) != 1 {
		t.Fatalf("snapshots %+v", snaps)
	}
	if got := strings.Join(refFiles(t, repo, snaps[0].Ref), " "); got != ".gitignore main.go run.go" {
		t.Fatalf("snapshot holds %v", got)
	}
}

// A nested repo with no commit, or a path with a newline, skips the snapshot rather than failing the script.
func TestSnapshotSkipsWhatItCannotTake(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n")
	snapGit(t, r.wt, "init", "-q", "nested")
	writeSnapFile(t, filepath.Join(r.wt, "nested", "f"), "x\n")
	r.f.takeSnapshots(context.Background(), t0)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("nested repo snapshotted %+v", s)
	}
	if err := os.RemoveAll(filepath.Join(r.wt, "nested")); err != nil {
		t.Fatal(err)
	}
	writeSnapFile(t, filepath.Join(r.wt, "a\nb"), "x\n")
	r.f.takeSnapshots(context.Background(), t0.Add(time.Minute))
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("newline path snapshotted %+v", s)
	}
}

// A worktree with more untracked files than snapshots.max_untracked is skipped.
func TestSnapshotSkipsTooManyUntrackedFiles(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	r.f.cfg.Snapshots.MaxUntracked = 2
	for _, n := range []string{"a", "b", "c"} {
		writeSnapFile(t, filepath.Join(r.wt, n+".go"), "package main\n")
	}
	r.f.takeSnapshots(context.Background(), t0)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("snapshotted %+v", s)
	}
	r.f.cfg.Snapshots.MaxUntracked = 3
	r.f.takeSnapshots(context.Background(), t0.Add(time.Minute))
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 1 {
		t.Fatalf("at the cap: %+v", s)
	}
}

// Neither hooks nor filters run: a reference-transaction hook and a clean filter that fails.
func TestSnapshotRunsNoHooksOrFilters(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	repo := filepath.Join(r.code, "app")
	mark := filepath.Join(t.TempDir(), "ran")
	writeSnapFile(t, filepath.Join(repo, ".git", "hooks", "reference-transaction"), "#!/bin/sh\ntouch "+mark+"\n")
	if err := os.Chmod(filepath.Join(repo, ".git", "hooks", "reference-transaction"), 0o755); err != nil {
		t.Fatal(err)
	}
	snapGit(t, repo, "config", "filter.boom.clean", "touch "+mark+"; false")
	snapGit(t, repo, "config", "filter.boom.required", "true")
	writeSnapFile(t, filepath.Join(r.wt, ".gitattributes"), "*.txt filter=boom\n")
	writeSnapFile(t, filepath.Join(r.wt, "a.txt"), "text\n")
	r.f.takeSnapshots(context.Background(), t0)
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 1 {
		t.Fatalf("snapshots %+v", s)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a hook or a filter ran")
	}
}

// The session's last cwd picks the worktree over one it named later, and a
// worktree a sibling slot is in is never picked.
func TestSnapshotPicksTheCwdsWorktreeAndNeverASiblings(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	repo := filepath.Join(r.code, "app")
	y := filepath.Join(r.code, ".worktrees", "agent-03", "y")
	snapGit(t, repo, "worktree", "add", "-q", "-b", "fleet/agent-03/y", y)
	writeSnapFile(t, filepath.Join(r.wt, "x.go"), "package main\n")
	writeSnapFile(t, filepath.Join(y, "y.go"), "package main\n")
	home := r.hdir
	tr := filepath.Join(home, ".claude", "projects", "-work", "s1.jsonl")
	writeSnapFile(t, tr, `{"cwd":"`+y+`/sub","type":"user"}`+"\n"+`{"cmd":"ls `+r.wt+`/"}`+"\n")
	r.f.takeSnapshots(context.Background(), t0)
	snaps, _ := r.f.db.Snapshots("T1")
	if len(snaps) != 1 || snaps[0].Branch != "fleet/agent-03/y" {
		t.Fatalf("snapshots %+v, want y's", snaps)
	}

	a := r.f.cfg.Agents["agent-03"]
	a.Slots = 2
	r.f.cfg.Agents["agent-03"] = a
	writeSnapFile(t, filepath.Join(r.work, ".fleet", "slot-2", "current"), "s2\n")
	writeSnapFile(t, filepath.Join(home, ".claude", "projects", "-work", "s2.jsonl"), `{"cwd":"`+y+`","type":"user"}`+"\n")
	writeSnapFile(t, filepath.Join(y, "y.go"), "package main\n\n// more\n")
	r.f.takeSnapshots(context.Background(), t0.Add(time.Minute))
	snaps, _ = r.f.db.Snapshots("T1")
	if len(snaps) != 2 || snaps[1].Branch != "fleet/agent-03/x" {
		t.Fatalf("snapshots %+v, want x's once slot 2 is in y", snaps)
	}
}

// A worker whose container is down or out of reach, or a sandbox agent, is not asked.
func TestSnapshotSkipsDownUnreachableAndSandboxWorkers(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n")
	asked := 0
	in := r.f.snaps.in
	r.f.snaps.in = func(ctx context.Context, w, s string, args ...string) ([]byte, error) {
		asked++
		return in(ctx, w, s, args...)
	}
	for _, st := range []reconcile.State{{Name: "agent-03", Phase: reconcile.Down}, {Name: "agent-03", Phase: reconcile.Working, UnreachableSince: t0}} {
		r.f.setState(st)
		r.f.takeSnapshots(context.Background(), t0)
	}
	r.f.setState(reconcile.State{Name: "agent-03", Phase: reconcile.Working})
	a := r.f.cfg.Agents["agent-03"]
	a.Sandbox = true
	r.f.cfg.Agents["agent-03"] = a
	r.f.takeSnapshots(context.Background(), t0)
	if asked != 0 {
		t.Fatalf("asked %d times", asked)
	}
	a.Sandbox = false
	r.f.cfg.Agents["agent-03"] = a
	r.f.takeSnapshots(context.Background(), t0)
	if asked != 1 {
		t.Fatalf("asked %d times, want once", asked)
	}
}

// A closed task's refs the ledger never knew are deleted with its old snapshots.
func TestDroppingSnapshotsDeletesRefsTheLedgerMissed(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	ctx := context.Background()
	repo := filepath.Join(r.code, "app")
	writeSnapFile(t, filepath.Join(r.wt, "run.go"), "package main\n")
	r.f.takeSnapshots(ctx, t0)
	snapGit(t, repo, "update-ref", "refs/fleet/snap/T1/9", "HEAD")
	snapGit(t, repo, "update-ref", "refs/fleet/snap/T10/1", "HEAD")
	if err := r.f.db.CloseTask("T1", t0.Add(time.Hour), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	r.f.dropSnapshots(ctx, t0.Add(r.f.cfg.Snapshots.Keep+time.Hour))
	if refs := snapGit(t, repo, "for-each-ref", "--format=%(refname)", "refs/fleet/snap/"); refs != "refs/fleet/snap/T10/1" {
		t.Fatalf("refs left: %q", refs)
	}
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 0 {
		t.Fatalf("left %+v", s)
	}
}

// A repo whose directory is no git checkout is skipped, and logged once until that changes.
func TestSnapshotsSkipARepoThatIsNotAWorkTree(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	if err := os.Mkdir(filepath.Join(r.code, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.f.db.SetTaskRepo("T1", "plain"); err != nil {
		t.Fatal(err)
	}
	var lines []string
	r.f.Log = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	pass := func() {
		r.f.takeSnapshots(context.Background(), t0)
		r.f.dropSnapshots(context.Background(), t0)
	}
	pass()
	pass()
	if len(lines) != 1 || !strings.Contains(lines[0], "plain is not a git work tree") {
		t.Fatalf("logged %q", lines)
	}
	snapGit(t, filepath.Join(r.code, "plain"), "init", "-q")
	pass()
	if err := os.Rename(filepath.Join(r.code, "plain", ".git"), filepath.Join(r.code, "plain", "gone")); err != nil {
		t.Fatal(err)
	}
	lines = nil
	pass()
	pass()
	if n := strings.Count(strings.Join(lines, "\n"), "not a git work tree"); n != 1 {
		t.Fatalf("after it stopped being one: %q", lines)
	}
}
