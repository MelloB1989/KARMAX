package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scanBox is a box with n worktrees of one repo under /work/wt, named so that
// their order on disk is wt-01, wt-02, …
func scanBox(t *testing.T, n int) (*local, []string) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed (it is in the image)")
	}
	l := newLocal(t)
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	repo := filepath.Join(t.TempDir(), "repo")
	git(".", "init", "-q", repo)
	git(repo, "commit", "-q", "--allow-empty", "-m", "base")
	var paths []string
	for i := 1; i <= n; i++ {
		p := filepath.Join(l.work, "wt", fmt.Sprintf("wt-%02d", i))
		git(repo, "worktree", "add", "-q", "-b", fmt.Sprintf("b%02d", i), p)
		paths = append(paths, p)
	}
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("FLEET_CODE", t.TempDir())
	return l, paths
}

func leftovers(t *testing.T) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "*"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// However the worktrees are shared out, each is listed once, in the order they
// lie on disk, with its own state; nothing is left in the temporary directory.
func TestEveryWorktreeIsListedOnceInOrder(t *testing.T) {
	l, paths := scanBox(t, 11)
	for i := range 10 { // a status long enough to be written in pieces
		name := strings.Repeat(fmt.Sprintf("long-%d-", i), 30)
		if err := os.WriteFile(filepath.Join(paths[4], name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wts, err := l.a.Worktrees(context.Background())
	if err != nil || len(wts) != len(paths) {
		t.Fatalf("%d worktrees, want %d: %v", len(wts), len(paths), err)
	}
	for i, w := range wts {
		dirty := 0
		if i == 4 {
			dirty = 10
		}
		if w.Path != paths[i] || w.Dirty != dirty || w.Branch != fmt.Sprintf("b%02d", i+1) {
			t.Errorf("worktree %d: %+v", i, w)
		}
	}
	if n := strings.Count(wts[4].Status, "\n") + 1; n != 8 {
		t.Errorf("%d status lines, want the first 8", n)
	}
	if got := leftovers(t); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
}

// A worktree left out would read as gone: a part that fails fails the look.
func TestAPartThatFailsFailsTheWholeLook(t *testing.T) {
	l, paths := scanBox(t, 6)
	jq, _ := exec.LookPath("jq")
	stub := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *%s*) exit 5 ;; esac\nexec %s \"$@\"\n", paths[2], jq)
	if err := os.WriteFile(filepath.Join(l.bin, "jq"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if wts, err := l.a.Worktrees(context.Background()); err == nil {
		t.Fatalf("no error, and %d worktrees", len(wts))
	}
	if got := leftovers(t); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
}

// A look stopped at its deadline ends every part and takes its files with it.
func TestALookStoppedAtItsDeadlineLeavesNothing(t *testing.T) {
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("no timeout command")
	}
	l, _ := scanBox(t, 6)
	real, _ := exec.LookPath("git")
	pids := filepath.Join(t.TempDir(), "pids")
	stub := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *' status '*) echo $$ >>%s; exec sleep 60 ;; esac\nexec %s \"$@\"\n", pids, real)
	if err := os.WriteFile(filepath.Join(l.bin, "git"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second) // readMin makes it 5 s in the box
	defer cancel()
	if _, err := l.a.Worktrees(ctx); err == nil {
		t.Fatal("no error")
	}
	body, _ := os.ReadFile(pids)
	started := strings.Fields(string(body))
	if len(started) < 2 {
		t.Fatalf("%d parts ran side by side, want several", len(started))
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		var alive []string
		for _, p := range started {
			if exec.Command("kill", "-0", p).Run() == nil {
				alive = append(alive, p)
			}
		}
		left := leftovers(t)
		if len(alive) == 0 && len(left) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("still running %v, left behind %v", alive, left)
		}
	}
}

// Clean means clean without the two more walks of snap, unless git status may
// be hiding something: then the whole check runs, and finds it.
func TestOnlyWorktreesThatMayHideWorkAreWalkedAgain(t *testing.T) {
	l, paths := scanBox(t, 6)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(dir, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const clean, assumed, skipped, marked, ignoring, plain = 0, 1, 2, 3, 4, 5
	for _, p := range paths {
		write(p, "one")
		run(p, "add", "a.txt")
		run(p, "commit", "-q", "-m", "a")
	}
	run(paths[assumed], "update-index", "--assume-unchanged", "a.txt")
	write(paths[assumed], "hidden work")
	run(paths[skipped], "update-index", "--skip-worktree", "a.txt")
	write(paths[skipped], "hidden work")
	run(paths[marked], "update-index", "--assume-unchanged", "a.txt") // marked, not edited
	if err := os.WriteFile(filepath.Join(paths[ignoring], ".gitmodules"), []byte("[submodule \"s\"]\n\tpath = s\n\turl = ./s\n\tignore = all\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(paths[ignoring], "add", ".gitmodules")
	run(paths[ignoring], "commit", "-q", "-m", "modules")

	real, _ := exec.LookPath("git")
	log := filepath.Join(t.TempDir(), "adds")
	stub := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *' add -A') echo \"$*\" >>%s ;; esac\nexec %s \"$@\"\n", log, real)
	if err := os.WriteFile(filepath.Join(l.bin, "git"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	wts, err := l.a.Worktrees(context.Background())
	if err != nil || len(wts) != len(paths) {
		t.Fatalf("%d worktrees: %v", len(wts), err)
	}
	body, _ := os.ReadFile(log)
	for i, want := range map[int]struct {
		dirty  int
		walked bool
	}{clean: {0, false}, assumed: {1, true}, skipped: {1, true}, marked: {0, true}, ignoring: {0, true}, plain: {0, false}} {
		if wts[i].Dirty != want.dirty {
			t.Errorf("worktree %d: dirty %d, want %d", i, wts[i].Dirty, want.dirty)
		}
		if got := strings.Contains(string(body), paths[i]+" "); got != want.walked {
			t.Errorf("worktree %d: walked again %v, want %v", i, got, want.walked)
		}
	}
}
