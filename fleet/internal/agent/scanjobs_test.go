package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	if dash, err := exec.LookPath("dash"); err == nil { // the image's sh
		if err := os.Symlink(dash, filepath.Join(l.bin, "sh")); err != nil {
			t.Fatal(err)
		}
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

// walks stubs git to log each snapshot's walk, after the lines of before, and
// is what says whether a worktree was walked again.
func walks(t *testing.T, l *local, before string) func(path string) bool {
	t.Helper()
	real, _ := exec.LookPath("git")
	log := filepath.Join(t.TempDir(), "adds")
	stub := fmt.Sprintf("#!/bin/sh\n%s\ncase \"$*\" in *' add -A') echo \"$*\" >>%s ;; esac\nexec %s \"$@\"\n", before, log, real)
	if err := os.WriteFile(filepath.Join(l.bin, "git"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(path string) bool {
		body, _ := os.ReadFile(log)
		return strings.Contains(string(body), path+" ")
	}
}

// However .gitmodules spells it, a submodule it has git ignore is seen; a
// file git cannot read is no "none".
func TestAnIgnoredSubmoduleIsSeenHoweverItIsWritten(t *testing.T) {
	bodies := []struct {
		body   string
		walked bool
	}{
		{"[submodule \"s\"]\n\tpath = s\n", false},
		{"[submodule \"s\"] ignore = all\n", true},
		{"[submodule \"s\"]\n\tIgnore = all\n", true},
		{"[submodule \"s\"]\n\tpath = s\n\tignore = dirty\n", true},
		{"[submodule \"ignore\"]\n\tpath = ignore\n# ignore = all\n", false},
		{"", false},
	}
	l, paths := scanBox(t, len(bodies))
	for i, b := range bodies {
		write(t, paths[i], ".gitmodules", b.body)
		run(t, paths[i], "git", "add", ".gitmodules")
		run(t, paths[i], "git", "commit", "-qm", "modules")
	}
	walked := walks(t, l, "")
	wts, err := l.a.Worktrees(context.Background())
	if err != nil || len(wts) != len(paths) {
		t.Fatalf("%d worktrees: %v", len(wts), err)
	}
	for i, b := range bodies {
		if wts[i].Dirty != 0 {
			t.Errorf("%q: dirty %d", b.body, wts[i].Dirty)
		}
		if got := walked(paths[i]); got != b.walked {
			t.Errorf("%q: walked again %v, want %v", b.body, got, b.walked)
		}
	}
}

// A check that fails, or is killed, cannot say that nothing is hidden: the
// snapshot is taken, and finds what is.
func TestACheckThatCannotSayIsNotAYes(t *testing.T) {
	for _, c := range []struct{ name, git, grep string }{
		{name: "git config exits 128", git: `case "$*" in *' config --get-regexp '*) exit 128 ;; esac`},
		{name: "git config of .gitmodules exits 128", git: `case "$*" in *' config -f .gitmodules '*) exit 128 ;; esac`},
		{name: "git config is killed", git: `case "$*" in *' config --get-regexp '*) kill -9 $$ ;; esac`},
		{name: "grep exits 2", grep: "exit 2"},
		{name: "grep is killed", grep: "kill -9 $$"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, paths := scanBox(t, 2)
			write(t, paths[1], "a.txt", "one")
			run(t, paths[1], "git", "add", "a.txt")
			run(t, paths[1], "git", "commit", "-qm", "a")
			dirty := 0
			if c.grep != "" { // the check that would have seen it
				run(t, paths[1], "git", "update-index", "--assume-unchanged", "a.txt")
				write(t, paths[1], "a.txt", "hidden work")
				dirty = 1
				real, _ := exec.LookPath("grep")
				stub := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *'[a-zS]'*) %s ;; esac\nexec %s \"$@\"\n", c.grep, real)
				if err := os.WriteFile(filepath.Join(l.bin, "grep"), []byte(stub), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			walked := walks(t, l, c.git)
			wts, err := l.a.Worktrees(context.Background())
			if err != nil || len(wts) != 2 {
				t.Fatalf("%d worktrees: %v", len(wts), err)
			}
			if wts[0].Dirty != 0 || wts[1].Dirty != dirty {
				t.Errorf("dirty %d and %d, want 0 and %d", wts[0].Dirty, wts[1].Dirty, dirty)
			}
			for _, p := range paths {
				if !walked(p) {
					t.Errorf("%s: no snapshot", p)
				}
			}
		})
	}
}

// Worktrees made while some parts have not started change nothing for them:
// each that was there is listed once, whatever its name.
func TestAWorktreeMadeDuringTheLookMovesNoOther(t *testing.T) {
	l, paths := scanBox(t, 12)
	for i, name := range []string{"wt-20 a  b", "wt-21\nline", "wt-22*"} {
		p := filepath.Join(l.work, "wt", name)
		run(t, paths[0], "git", "worktree", "add", "-q", "-b", fmt.Sprintf("odd%d", i), p)
		paths = append(paths, p)
	}
	// Parts 3 to 5 wait for the file go; the others are under way by then.
	start := filepath.Join(t.TempDir(), "go")
	late := strings.Replace(worktreesScript, "work() {\n", "work() {\n  case $1 in [345]) while [ ! -e '"+start+"' ]; do sleep 0.05; done ;; esac\n", 1)
	if late == worktreesScript {
		t.Fatal("no work() to delay")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(l.bin, "sh"), append([]string{"-c", late, "sh"}, l.a.slotArgs(l.a.Name)...)...)
	var out, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2, 6} { // the first of parts 1, 2 and 0
		pat := filepath.Join(os.Getenv("TMPDIR"), "fleet-scan.*", fmt.Sprintf("wt%05d", n))
		for {
			if m, _ := filepath.Glob(pat); len(m) == 1 {
				break
			}
			if ctx.Err() != nil {
				t.Fatalf("part of worktree %d never started: %s", n, stderr.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	run(t, paths[0], "git", "worktree", "add", "-q", "-b", "new", filepath.Join(l.work, "wt", "wt-00"))
	if err := os.WriteFile(start, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	wts, err := parseWorktrees([]byte(out.String()), 1)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range wts {
		got = append(got, w.Path)
		if w.Dirty != 0 || w.Branch == "" {
			t.Errorf("%q: %+v", w.Path, w)
		}
	}
	if !slices.Equal(got, paths) {
		t.Errorf("listed %q\nwant   %q", got, paths)
	}
	if left := leftovers(t); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// What a repository's config keeps git status from showing is listed all the
// same. Where the file system takes .GIT for .git, names that differ only in
// case are left to git: there they are one file.
func TestWhatTheConfigHidesIsListed(t *testing.T) {
	for _, c := range []struct {
		name  string
		mess  func(t *testing.T, repo, wt string)
		dirty int
	}{
		{"case", hideCase, 1},
		{"exec bit", hideMode, 1},
		{"same size and time", hideStat, 1},
		{"case, .GIT is .git", func(t *testing.T, repo, wt string) {
			if err := os.Symlink(".git", filepath.Join(wt, ".GIT")); err != nil {
				t.Skip(err)
			}
			hideCase(t, repo, wt)
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, paths := scanBox(t, 1)
			wt := paths[0]
			write(t, wt, "a.go", "package a\n")
			run(t, wt, "git", "add", "a.go")
			run(t, wt, "git", "commit", "-qm", "a")
			c.mess(t, wt, wt)
			if st := run(t, wt, "git", "status", "--porcelain"); st != "" {
				t.Fatalf("git status shows %q: the test hides nothing", st)
			}
			wts, err := l.a.Worktrees(context.Background())
			if err != nil || len(wts) != 1 || wts[0].Dirty != c.dirty {
				t.Fatalf("got %+v, %v, want dirty %d", wts, err, c.dirty)
			}
		})
	}
}
