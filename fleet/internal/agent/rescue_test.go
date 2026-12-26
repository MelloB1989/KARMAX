package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// gitRepo is a clone of a bare remote, with a worktree on its own branch,
// pushed: what an agent leaves when it reports.
func gitRepo(t *testing.T) (remote, repo, wt string) {
	t.Helper()
	dir := t.TempDir()
	remote, repo, wt = filepath.Join(dir, "remote.git"), filepath.Join(dir, "repo"), filepath.Join(dir, "wt", "repo.agent-01-x")
	run(t, dir, "git", "init", "-q", "--bare", "-b", "main", remote)
	run(t, dir, "git", "clone", "-q", remote, repo)
	write(t, repo, "README", "hello\n")
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-qm", "first")
	run(t, repo, "git", "push", "-q", "origin", "main")
	run(t, repo, "git", "worktree", "add", "-q", "-b", "fleet/agent-01/x", wt)
	run(t, repo, "git", "worktree", "lock", "--reason", "fleet", wt)
	write(t, wt, "a.go", "package a\n")
	run(t, wt, "git", "add", "-A")
	run(t, wt, "git", "commit", "-qm", "work")
	run(t, wt, "git", "push", "-q", "origin", "fleet/agent-01/x")
	return remote, repo, wt
}

func run(t *testing.T, dir string, argv ...string) string {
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

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rescue(t *testing.T, args ...string) Rescue {
	t.Helper()
	out, err := exec.Command("sh", append([]string{"-c", RescueScript, "sh"}, args...)...).Output()
	if err != nil {
		t.Fatalf("rescue: %v", err)
	}
	r, err := ParseRescue(out)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// rescueAll runs both steps, as fleetd does: the rescue, between (the
// caller's look), then the drop by the marker.
func rescueAll(t *testing.T, wt, task string, between func()) Rescue {
	t.Helper()
	r := rescue(t, wt, task, "rescue", "", "0", "", "", "")
	if r.Result != RescueReady {
		return r
	}
	if between != nil {
		between()
	}
	force := "0"
	if r.Ref != "" {
		force = "1"
	}
	d := rescue(t, wt, task, "drop", "", "0", "", r.Mark, force)
	switch {
	case d.Result != RescueRemoved:
		d.Ref = r.Ref
		return d
	case r.Ref != "":
		return Rescue{Result: RescueRescued, Ref: r.Ref, Why: r.Why}
	}
	return Rescue{Result: RescueRemoved, Why: r.Why}
}

func gone(t *testing.T, wt string) bool {
	t.Helper()
	_, err := os.Stat(wt)
	return os.IsNotExist(err)
}

var rescueRef = regexp.MustCompile(`^refs/fleet/rescue/t1/[0-9]{19}-[0-9a-f]{7,}$`)

func TestRescueScript(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mess   func(t *testing.T, wt string)
		result string
		ref    bool
	}{
		{name: "clean is removed", mess: func(*testing.T, string) {}, result: RescueRemoved},
		{name: "dirty is rescued, then removed", mess: func(t *testing.T, wt string) {
			write(t, wt, "a.go", "package a // changed\n")
			write(t, wt, "new.go", "package a\n")
		}, result: RescueRescued, ref: true},
		{name: "unpushed is rescued, then removed", mess: func(t *testing.T, wt string) {
			write(t, wt, "b.go", "package a\n")
			run(t, wt, "git", "add", "-A")
			run(t, wt, "git", "commit", "-qm", "more")
		}, result: RescueRescued, ref: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, repo, wt := gitRepo(t)
			pushed := run(t, remote, "git", "rev-parse", "fleet/agent-01/x")
			tc.mess(t, wt)
			head := run(t, wt, "git", "rev-parse", "HEAD")
			if r := rescue(t, wt, "t1", "dry", "", "0", "", "", ""); !strings.HasPrefix(r.Result, "would-") {
				t.Fatalf("dry run: %+v", r)
			}
			if gone(t, wt) {
				t.Fatal("the dry run removed it")
			}
			r := rescueAll(t, wt, "t1", nil)
			if r.Result != tc.result || rescueRef.MatchString(r.Ref) != tc.ref {
				t.Fatalf("got %+v, want %s", r, tc.result)
			}
			if !gone(t, wt) {
				t.Fatal("still there")
			}
			// The branch stays; the rescue never publishes it.
			if got := run(t, repo, "git", "rev-parse", "fleet/agent-01/x"); got != head {
				t.Fatalf("branch at %s, want %s", got, head)
			}
			if got := run(t, remote, "git", "rev-parse", "fleet/agent-01/x"); got != pushed {
				t.Fatalf("remote branch at %s, want it left at %s", got, pushed)
			}
			if !tc.ref {
				return
			}
			snap := run(t, remote, "git", "rev-parse", r.Ref)
			if snap == head {
				return
			}
			if p := run(t, remote, "git", "rev-parse", snap+"^"); p != head {
				t.Fatalf("snapshot's parent %s, want %s", p, head)
			}
			if body := run(t, remote, "git", "show", snap+":new.go"); body != "package a" {
				t.Fatalf("new.go in the snapshot: %q", body)
			}
		})
	}
}

// A push that fails keeps the worktree, as it was; the next try rescues it
// to a ref of its own.
func TestRescueScriptKeepsWhatCannotBePushed(t *testing.T) {
	t.Parallel()
	remote, repo, wt := gitRepo(t)
	write(t, wt, "a.go", "package a // changed\n")
	run(t, repo, "git", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "nowhere.git"))
	r := rescueAll(t, wt, "t1", nil)
	if r.Result != RescuePending || !rescueRef.MatchString(r.Ref) {
		t.Fatalf("got %+v", r)
	}
	if gone(t, wt) {
		t.Fatal("removed with its work unpushed")
	}
	if st := run(t, wt, "git", "status", "--porcelain"); st != "M a.go" {
		t.Fatalf("the worktree changed: %q", st)
	}
	run(t, repo, "git", "remote", "set-url", "origin", remote)
	r2 := rescueAll(t, wt, "t1", nil)
	if r2.Result != RescueRescued || r2.Ref == r.Ref {
		t.Fatalf("retry: %+v after %+v", r2, r)
	}
	if !gone(t, wt) {
		t.Fatal("still there after the retry")
	}
	run(t, remote, "git", "rev-parse", "--verify", r2.Ref)
}

// Two rescues of one task never share a ref, and neither is forced over
// what the remote has.
func TestRescueRefsAreUnique(t *testing.T) {
	t.Parallel()
	remote, repo, wt := gitRepo(t)
	other := filepath.Join(filepath.Dir(wt), "repo.agent-01-y")
	run(t, repo, "git", "worktree", "add", "-q", "-b", "fleet/agent-01/y", other)
	write(t, wt, "a.go", "package a // one\n")
	write(t, other, "a.go", "package a // two\n")
	r1, r2 := rescueAll(t, wt, "t1", nil), rescueAll(t, other, "t1", nil)
	if r1.Result != RescueRescued || r2.Result != RescueRescued || r1.Ref == r2.Ref {
		t.Fatalf("got %+v and %+v", r1, r2)
	}
	if run(t, remote, "git", "show", r1.Ref+":a.go") != "package a // one" || run(t, remote, "git", "show", r2.Ref+":a.go") != "package a // two" {
		t.Fatal("a rescue was written over")
	}
	if strings.Contains(RescueScript, `"+$`) || strings.Contains(RescueScript, "push -f") || strings.Contains(RescueScript, "--force-with") {
		t.Fatal("the script force-pushes")
	}
}

// A worktree changed after its task ended is in use again: left alone.
func TestRescueScriptLeavesAWorktreeInUse(t *testing.T) {
	t.Parallel()
	_, _, wt := gitRepo(t)
	write(t, wt, "a.go", "package a // changed\n")
	if r := rescue(t, wt, "t1", "rescue", "", "1000", "", "", ""); r.Result != RescueUsed {
		t.Fatalf("got %+v", r)
	}
	if gone(t, wt) {
		t.Fatal("removed")
	}
	if r := rescue(t, filepath.Join(wt, "nope"), "t1", "rescue", "", "0", "", "", ""); r.Result != RescueGone {
		t.Fatalf("missing: %+v", r)
	}
}

// Anything that changes between the rescue and the drop keeps the
// worktree: a file written, one put back with its old mtime (the tree
// differs), one only ignored files hold, a process working in it.
func TestRescueScriptDropsNothingChangedSinceItsMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		between func(t *testing.T, wt string) func()
	}{
		{name: "written", between: func(t *testing.T, wt string) func() {
			write(t, wt, "late.go", "package a // written after the snapshot\n")
			return nil
		}},
		{name: "old mtime", between: func(t *testing.T, wt string) func() {
			write(t, wt, "a.go", "package a // other\n")
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(wt, "a.go"), old, old); err != nil {
				t.Fatal(err)
			}
			return nil
		}},
		{name: "ignored", between: func(t *testing.T, wt string) func() {
			write(t, wt, "build.log", "still building\n")
			return nil
		}},
		{name: "a process in it", between: func(t *testing.T, wt string) func() {
			cmd := exec.Command("sleep", "30")
			cmd.Dir = wt
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, wt := gitRepo(t)
			write(t, wt, ".gitignore", "*.log\n")
			write(t, wt, "a.go", "package a // changed\n")
			var stop func()
			r := rescueAll(t, wt, "t1", func() {
				time.Sleep(20 * time.Millisecond)
				stop = tc.between(t, wt)
			})
			if stop != nil {
				stop()
			}
			if r.Result != RescueUsed || !rescueRef.MatchString(r.Ref) {
				t.Fatalf("got %+v", r)
			}
			if gone(t, wt) {
				t.Fatal("removed though it changed after the snapshot")
			}
		})
	}
}

// A repository or submodule inside the worktree with work of its own is
// never forced over: the rescue fails and keeps it.
func TestRescueScriptKeepsNestedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mess func(t *testing.T, wt string)
	}{
		{name: "nested repository, uncommitted", mess: func(t *testing.T, wt string) {
			n := filepath.Join(wt, "vendor", "lib")
			run(t, wt, "git", "init", "-q", n)
			write(t, n, "x.go", "package x\n")
		}},
		{name: "nested repository, unpushed", mess: func(t *testing.T, wt string) {
			n := filepath.Join(wt, "lib")
			run(t, wt, "git", "init", "-q", n)
			write(t, n, "x.go", "package x\n")
			run(t, n, "git", "add", "-A")
			run(t, n, "git", "commit", "-qm", "local only")
		}},
		{name: "nested repository, a stash", mess: func(t *testing.T, wt string) {
			n := filepath.Join(wt, "lib")
			run(t, wt, "git", "init", "-q", n)
			write(t, n, "x.go", "package x\n")
			run(t, n, "git", "add", "-A")
			run(t, n, "git", "commit", "-qm", "x")
			run(t, n, "git", "remote", "add", "origin", n)
			run(t, n, "git", "fetch", "-q", "origin")
			write(t, n, "x.go", "package x // stashed\n")
			run(t, n, "git", "stash", "-q")
		}},
		{name: "submodule, a branch no remote has", mess: func(t *testing.T, wt string) {
			s := submodule(t, wt)
			run(t, s, "git", "checkout", "-qb", "side")
			write(t, s, "s.go", "package s // side\n")
			run(t, s, "git", "commit", "-qam", "side only")
			run(t, s, "git", "checkout", "-q", "-")
		}},
		{name: "submodule, a tag no remote has", mess: func(t *testing.T, wt string) {
			s := submodule(t, wt)
			write(t, s, "s.go", "package s // tagged\n")
			run(t, s, "git", "commit", "-qam", "tagged only")
			run(t, s, "git", "tag", "v9")
			run(t, s, "git", "checkout", "-q", "HEAD~1")
		}},
		{name: "submodule, a stash", mess: func(t *testing.T, wt string) {
			s := submodule(t, wt)
			write(t, s, "s.go", "package s // stashed\n")
			run(t, s, "git", "stash", "-q")
		}},
		{name: "submodule, assume-unchanged", mess: func(t *testing.T, wt string) {
			s := submodule(t, wt)
			run(t, s, "git", "update-index", "--assume-unchanged", "s.go")
			write(t, s, "s.go", "package s // hidden\n")
		}},
		{name: "submodule, unpushed", mess: func(t *testing.T, wt string) {
			sub := filepath.Join(t.TempDir(), "sub.git")
			seed := filepath.Join(t.TempDir(), "seed")
			run(t, wt, "git", "init", "-q", "--bare", "-b", "main", sub)
			run(t, wt, "git", "clone", "-q", sub, seed)
			write(t, seed, "s.go", "package s\n")
			run(t, seed, "git", "add", "-A")
			run(t, seed, "git", "commit", "-qm", "s")
			run(t, seed, "git", "push", "-q", "origin", "HEAD:main")
			run(t, wt, "git", "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
			run(t, wt, "git", "commit", "-qm", "sub")
			run(t, wt, "git", "push", "-q", "origin", "fleet/agent-01/x")
			write(t, filepath.Join(wt, "sub"), "s.go", "package s // local\n")
			run(t, filepath.Join(wt, "sub"), "git", "commit", "-qam", "local only")
			run(t, wt, "git", "add", "-A")
			run(t, wt, "git", "commit", "-qm", "bump")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, wt := gitRepo(t)
			tc.mess(t, wt)
			r := rescueAll(t, wt, "t1", nil)
			if r.Result != RescueFailed || !strings.Contains(r.Why, wt+"/") {
				t.Fatalf("got %+v", r)
			}
			if gone(t, wt) {
				t.Fatal("removed over nested work")
			}
		})
	}
}

// Untracked files on the deny-list or over the size cap are not rescued:
// the rest is, and the worktree stays for review, the skipped named.
func TestRescueScriptSkipsSecretsAndBigFiles(t *testing.T) {
	t.Parallel()
	remote, _, wt := gitRepo(t)
	write(t, wt, "a.go", "package a // changed\n")
	for _, n := range []string{".env.local", "server.pem", "tls.key", "id_ed25519", "creds.p12", "credentials.json"} {
		write(t, wt, n, "not for a remote\n")
	}
	if err := os.MkdirAll(filepath.Join(wt, ".secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, wt, ".secrets/token", "not for a remote\n")
	write(t, wt, "big.bin", strings.Repeat("x", 2048))
	r := rescue(t, wt, "t1", "rescue", "", "0", "1024", "", "")
	if r.Result != RescuePendingReview || !rescueRef.MatchString(r.Ref) {
		t.Fatalf("got %+v", r)
	}
	for _, n := range []string{".env.local", "big.bin", "credentials.json"} {
		if !strings.Contains(r.Why, n) {
			t.Errorf("%s is not named in %q", n, r.Why)
		}
	}
	if gone(t, wt) {
		t.Fatal("removed with files left out of its rescue")
	}
	files := run(t, remote, "git", "ls-tree", "-r", "--name-only", r.Ref)
	if files != "README\na.go" {
		t.Fatalf("the rescue holds %q", files)
	}
}

// The rescue goes to the worktree's repository's origin, whatever the
// branch's own remote is.
func TestRescueScriptPushesToTheReposOrigin(t *testing.T) {
	t.Parallel()
	remote, repo, wt := gitRepo(t)
	run(t, repo, "git", "remote", "add", "other", filepath.Join(t.TempDir(), "nowhere.git"))
	run(t, repo, "git", "config", "branch.fleet/agent-01/x.remote", "other")
	run(t, repo, "git", "config", "branch.fleet/agent-01/x.pushRemote", "other")
	write(t, wt, "a.go", "package a // changed\n")
	r := rescueAll(t, wt, "t1", nil)
	if r.Result != RescueRescued || !strings.Contains(r.Why, "pushed to origin") {
		t.Fatalf("got %+v", r)
	}
	run(t, remote, "git", "rev-parse", "--verify", r.Ref)
}

// A repository's own hooks never run in a rescue: agents can write its .git.
func TestRescueScriptRunsNoHooks(t *testing.T) {
	t.Parallel()
	_, repo, wt := gitRepo(t)
	ran := filepath.Join(t.TempDir(), "ran")
	for _, h := range []string{"pre-push", "post-checkout", "reference-transaction"} {
		hook := filepath.Join(repo, ".git", "hooks", h)
		if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, wt, "a.go", "package a // changed\n")
	if r := rescueAll(t, wt, "t1", nil); r.Result != RescueRescued {
		t.Fatalf("got %+v", r)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a hook ran")
	}
}

// submodule adds a submodule to the worktree, everything pushed, and
// returns its directory: its repository lives in the worktree's own git
// dir, which removing the worktree deletes.
func submodule(t *testing.T, wt string) string {
	t.Helper()
	sub := filepath.Join(t.TempDir(), "sub.git")
	seed := filepath.Join(t.TempDir(), "seed")
	run(t, wt, "git", "init", "-q", "--bare", "-b", "main", sub)
	run(t, wt, "git", "clone", "-q", sub, seed)
	write(t, seed, "s.go", "package s\n")
	run(t, seed, "git", "add", "-A")
	run(t, seed, "git", "commit", "-qm", "s")
	run(t, seed, "git", "push", "-q", "origin", "HEAD:main")
	run(t, wt, "git", "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	run(t, wt, "git", "commit", "-qm", "sub")
	run(t, wt, "git", "push", "-q", "origin", "fleet/agent-01/x")
	return filepath.Join(wt, "sub")
}

// hideCase, hideMode and hideStat each make a change in wt, which has a
// tracked a.go, that repo's config keeps git status from showing.
func hideCase(t *testing.T, repo, wt string) {
	t.Helper()
	run(t, repo, "git", "config", "core.ignoreCase", "true")
	write(t, wt, "A.GO", "package a // upper\n")
	if b, err := os.ReadFile(filepath.Join(wt, "a.go")); err != nil || string(b) != "package a\n" {
		t.Skip("this file system does not tell A.GO from a.go")
	}
}

func hideMode(t *testing.T, repo, wt string) {
	t.Helper()
	run(t, repo, "git", "config", "core.fileMode", "false")
	if err := os.Chmod(filepath.Join(wt, "a.go"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func hideStat(t *testing.T, repo, wt string) {
	t.Helper()
	run(t, repo, "git", "config", "core.checkStat", "minimal")
	p, old := filepath.Join(wt, "a.go"), time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	run(t, wt, "git", "update-index", "--refresh")
	// Saved as an editor does, by a rename: written in place within the same
	// second, its ctime too is the same to a git that compares seconds.
	next := filepath.Join(t.TempDir(), "a.go")
	if err := os.WriteFile(next, []byte("package b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(next, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, p); err != nil {
		t.Fatal(err)
	}
}

// Changes git status does not show are changes: an edit marked
// assume-unchanged or skip-worktree, an untracked file under
// status.showUntrackedFiles=no, and what core.ignoreCase, core.fileMode and
// core.checkStat hide. Each is rescued before the worktree goes.
func TestRescueScriptSeesHiddenChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, body string
		mess             func(t *testing.T, repo, wt string)
	}{
		{name: "assume-unchanged", file: "a.go", body: "package a // hidden", mess: func(t *testing.T, _, wt string) {
			run(t, wt, "git", "update-index", "--assume-unchanged", "a.go")
			write(t, wt, "a.go", "package a // hidden\n")
		}},
		{name: "skip-worktree", file: "a.go", body: "package a // hidden", mess: func(t *testing.T, _, wt string) {
			run(t, wt, "git", "update-index", "--skip-worktree", "a.go")
			write(t, wt, "a.go", "package a // hidden\n")
		}},
		{name: "untracked, not shown", file: "new.go", body: "package a // new", mess: func(t *testing.T, repo, wt string) {
			run(t, repo, "git", "config", "status.showUntrackedFiles", "no")
			write(t, wt, "new.go", "package a // new\n")
		}},
		{name: "untracked, another's name but for case", file: "A.GO", body: "package a // upper", mess: hideCase},
		{name: "exec bit", file: "a.go", body: "package a", mess: hideMode},
		{name: "same size and time", file: "a.go", body: "package b", mess: hideStat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, repo, wt := gitRepo(t)
			tc.mess(t, repo, wt)
			if st := run(t, wt, "git", "status", "--porcelain"); st != "" {
				t.Fatalf("git status shows %q: the test hides nothing", st)
			}
			if r := rescue(t, wt, "t1", "dry", "", "0", "", "", ""); r.Result != RescueWouldRescue {
				t.Fatalf("dry run: %+v", r)
			}
			r := rescueAll(t, wt, "t1", nil)
			if r.Result != RescueRescued || !rescueRef.MatchString(r.Ref) {
				t.Fatalf("got %+v", r)
			}
			if got := run(t, remote, "git", "show", r.Ref+":"+tc.file); got != tc.body {
				t.Fatalf("rescued %s = %q", tc.file, got)
			}
		})
	}
}

// What a rescue does not take keeps the worktree for review: an ignored
// .env written since it was made, a stash made on its branch.
func TestRescueScriptKeepsWhatItDoesNotTakeForReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, why, dry string
		mess           func(t *testing.T, wt string)
	}{
		{name: "an ignored .env", why: "ignored, on the deny-list", dry: RescueWouldKeep, mess: func(t *testing.T, wt string) {
			write(t, wt, ".env", "TOKEN=not-for-a-remote\n")
		}},
		// The stash is rescued too, and still kept for review.
		{name: "a stash on its branch", why: "1 stashed on fleet/agent-01/x", dry: RescueWouldRescue, mess: func(t *testing.T, wt string) {
			write(t, wt, "a.go", "package a // stashed\n")
			run(t, wt, "git", "stash", "-q")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, wt := gitRepo(t)
			write(t, wt, ".gitignore", ".env\n")
			run(t, wt, "git", "add", "-A")
			run(t, wt, "git", "commit", "-qm", "ignore")
			run(t, wt, "git", "push", "-q", "origin", "fleet/agent-01/x")
			time.Sleep(20 * time.Millisecond)
			tc.mess(t, wt)
			if r := rescue(t, wt, "t1", "dry", "", "0", "", "", ""); r.Result != tc.dry {
				t.Fatalf("dry run: %+v", r)
			}
			r := rescueAll(t, wt, "t1", nil)
			if r.Result != RescuePendingReview || !strings.Contains(r.Why, tc.why) {
				t.Fatalf("got %+v", r)
			}
			if gone(t, wt) {
				t.Fatal("removed")
			}
			// Released, it goes.
			if r := rescue(t, wt, "t1", "release", "", "0", "", "", ""); r.Result != RescueReady {
				t.Fatalf("release: %+v", r)
			}
		})
	}
}

// A rescue of a worktree unchanged since its last pushes nothing new.
func TestRescueScriptPushesAnUnchangedWorktreeOnce(t *testing.T) {
	t.Parallel()
	remote, _, wt := gitRepo(t)
	write(t, wt, "a.go", "package a // changed\n")
	write(t, wt, ".env", "TOKEN=x\n")
	r1 := rescue(t, wt, "t1", "rescue", "", "0", "", "", "")
	if r1.Result != RescuePendingReview || r1.Ref == "" || r1.Key() == "" {
		t.Fatalf("first: %+v", r1)
	}
	r2 := rescue(t, wt, "t1", "rescue", "", "0", "", "", "", r1.Key(), r1.Ref)
	if r2.Result != RescuePendingReview || r2.Ref != "" || r2.Key() != r1.Key() {
		t.Fatalf("unchanged: %+v", r2)
	}
	if refs := run(t, remote, "git", "for-each-ref", "--format=%(refname)", "refs/fleet/rescue/"); refs != r1.Ref {
		t.Fatalf("remote has %q", refs)
	}
	// Its last rescue gone from the remote, it is rescued again.
	run(t, remote, "git", "update-ref", "-d", r1.Ref)
	r3 := rescue(t, wt, "t1", "rescue", "", "0", "", "", "", r1.Key(), r1.Ref)
	if r3.Ref == "" || r3.Ref == r1.Ref {
		t.Fatalf("its last ref gone: %+v", r3)
	}
	run(t, remote, "git", "rev-parse", "--verify", r3.Ref)
	write(t, wt, "a.go", "package a // changed again\n")
	if r4 := rescue(t, wt, "t1", "rescue", "", "0", "", "", "", r3.Key(), r3.Ref); r4.Ref == "" || r4.Ref == r3.Ref {
		t.Fatalf("changed: %+v", r4)
	}
}

// A time check that cannot use GNU touch -d still sees what changed: one
// that cannot run at all keeps the worktree.
func TestRescueScriptSeesChangesWithoutGNUTouch(t *testing.T) {
	t.Parallel()
	_, _, wt := gitRepo(t)
	bin := t.TempDir()
	real, err := exec.LookPath("touch")
	if err != nil {
		t.Skip("no touch")
	}
	// A touch with no -d, as BSD's has none for @seconds.
	if err := os.WriteFile(filepath.Join(bin, "touch"), []byte("#!/bin/sh\ncase $1 in -d) exit 1 ;; esac\nexec "+real+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	since := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	write(t, wt, "a.go", "package a // changed after\n")
	cmd := exec.Command("sh", "-c", RescueScript, "sh", wt, "t1", "rescue", "", since, "", "", "")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if r, err := ParseRescue(out); err != nil || r.Result != RescueUsed {
		t.Fatalf("got %+v, %v", r, err)
	}
	// No touch that works: it cannot tell, so it is kept.
	if err := os.WriteFile(filepath.Join(bin, "touch"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, wt, "a.go", "package a // changed before\n")
	old := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Join(wt, "a.go"), old, old)
	cmd = exec.Command("sh", "-c", RescueScript, "sh", wt, "t1", "rescue", "", since, "", "", "")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err = cmd.Output()
	if r, perr := ParseRescue(out); err != nil || perr != nil || r.Result != RescueUsed || !strings.Contains(r.Why, "cannot tell") {
		t.Fatalf("got %+v, %v %v", r, err, perr)
	}
}

// A slot's current session that names the worktree's branch works in it;
// a branch with no slash (main) is in every transcript and is no sign.
func TestSessionUsingScriptMatchesTheBranch(t *testing.T) {
	t.Parallel()
	home, work := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, ".fleet", "slot-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(work, ".fleet", "slot-2"), "current", "s2\n")
	proj := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, proj, "s2.jsonl", `{"text":"git push origin fleet/agent-01/x on main"}`+"\n")
	using := func(path, branch string) string {
		cmd := exec.Command("sh", "-c", SessionUsingScript, "sh", path, branch)
		cmd.Env = append(os.Environ(), "HOME="+home, "FLEET_WORK="+work)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := using("/work/wt/repo.agent-01-x", "fleet/agent-01/x"); got != "2" {
		t.Fatalf("by branch: %q", got)
	}
	if got := using("/work/wt/repo.agent-01-y", "main"); got != "" {
		t.Fatalf("main: %q", got)
	}
}

// A rebase, merge, pick, revert or bisect in progress keeps the worktree
// for review, and what only its git dir holds (a rebase's autostash) is
// rescued: released, it goes with the autostash on the rescue ref.
func TestRescueScriptKeepsWorkInProgress(t *testing.T) {
	t.Parallel()
	conflict := func(t *testing.T, repo, wt string) string {
		t.Helper()
		write(t, repo, "a.go", "package a // main's\n")
		run(t, repo, "git", "add", "-A")
		run(t, repo, "git", "commit", "-qm", "main's a.go")
		return run(t, repo, "git", "rev-parse", "HEAD")
	}
	for _, tc := range []struct {
		name, why string
		mess      func(t *testing.T, repo, wt string) (autostash string)
	}{
		{name: "rebase -i --autostash stopped at edit", why: "rebase-merge", mess: func(t *testing.T, repo, wt string) string {
			write(t, wt, "README", "hello, stashed\n")
			cmd := exec.Command("git", "rebase", "-i", "--autostash", "--force-rebase", "origin/main")
			cmd.Dir = wt
			cmd.Env = append(os.Environ(), "GIT_SEQUENCE_EDITOR=sed -i 1s/^pick/edit/", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("rebase: %v\n%s", err, out)
			}
			if st := run(t, wt, "git", "status", "--porcelain"); st != "" {
				t.Fatalf("the autostash left %q", st)
			}
			gd := run(t, wt, "git", "rev-parse", "--path-format=absolute", "--git-dir")
			b, err := os.ReadFile(filepath.Join(gd, "rebase-merge", "autostash"))
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(string(b))
		}},
		{name: "merge conflict", why: "MERGE_HEAD", mess: func(t *testing.T, repo, wt string) string {
			conflict(t, repo, wt)
			fails(t, wt, "git", "merge", "main")
			return ""
		}},
		{name: "cherry-pick conflict", why: "CHERRY_PICK_HEAD", mess: func(t *testing.T, repo, wt string) string {
			c := conflict(t, repo, wt)
			fails(t, wt, "git", "cherry-pick", c)
			return ""
		}},
		{name: "bisect", why: "BISECT_LOG", mess: func(t *testing.T, repo, wt string) string {
			run(t, wt, "git", "bisect", "start", "HEAD", "HEAD~1")
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, repo, wt := gitRepo(t)
			stash := tc.mess(t, repo, wt)
			r := rescueAll(t, wt, "t1", nil)
			if r.Result != RescuePendingReview || !strings.Contains(r.Why, "in progress: ") || !strings.Contains(r.Why, tc.why) {
				t.Fatalf("got %+v", r)
			}
			if gone(t, wt) {
				t.Fatal("removed with work in progress")
			}
			if stash == "" {
				return
			}
			if !rescueRef.MatchString(r.Ref) {
				t.Fatalf("the autostash is not rescued: %+v", r)
			}
			rel := rescue(t, wt, "t1", "release", "", "0", "", "", "")
			if rel.Result != RescueReady {
				t.Fatalf("release: %+v", rel)
			}
			if d := rescue(t, wt, "t1", "drop", "", "0", "", rel.Mark, "1"); d.Result != RescueRemoved {
				t.Fatalf("drop: %+v", d)
			}
			run(t, remote, "git", "merge-base", "--is-ancestor", stash, r.Ref)
			if got := run(t, remote, "git", "show", stash+":README"); got != "hello, stashed" {
				t.Fatalf("the autostash holds %q", got)
			}
		})
	}
}

// fails runs a git command that stops on a conflict.
func fails(t *testing.T, dir string, argv ...string) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("%v did not stop on a conflict: %v\n%s", argv, err, out)
	}
}

// Commits only the worktree's HEAD reflog has (made detached, then left by a
// checkout) are rescued before it goes.
func TestRescueScriptRescuesCommitsOnlyItsReflogHas(t *testing.T) {
	t.Parallel()
	remote, _, wt := gitRepo(t)
	run(t, wt, "git", "checkout", "-q", "--detach")
	write(t, wt, "lost.go", "package a // detached\n")
	run(t, wt, "git", "add", "-A")
	run(t, wt, "git", "commit", "-qm", "detached")
	lost := run(t, wt, "git", "rev-parse", "HEAD")
	run(t, wt, "git", "checkout", "-q", "fleet/agent-01/x")
	if st := run(t, wt, "git", "status", "--porcelain"); st != "" {
		t.Fatalf("status %q", st)
	}
	r := rescueAll(t, wt, "t1", nil)
	if r.Result != RescueRescued || !strings.Contains(r.Why, "1 only in its reflog") {
		t.Fatalf("got %+v", r)
	}
	if !gone(t, wt) {
		t.Fatal("still there")
	}
	run(t, remote, "git", "merge-base", "--is-ancestor", lost, r.Ref)
}

// The safe step rescues nothing: anything to rescue or review keeps it, a
// repository in an ignored directory with commits of its own too; a clean
// one goes by its marker.
func TestRescueScriptSafeStepRemovesOnlyWhatHasNothingToLose(t *testing.T) {
	t.Parallel()
	_, _, wt := gitRepo(t)
	write(t, wt, ".gitignore", "vendor/\n")
	run(t, wt, "git", "add", "-A")
	run(t, wt, "git", "commit", "-qm", "ignore vendor")
	run(t, wt, "git", "push", "-q", "origin", "fleet/agent-01/x")
	n := filepath.Join(wt, "vendor", "lib")
	run(t, wt, "git", "init", "-q", n)
	write(t, n, "x.go", "package x\n")
	run(t, n, "git", "add", "-A")
	run(t, n, "git", "commit", "-qm", "local only")
	if st := run(t, wt, "git", "status", "--porcelain"); st != "" {
		t.Fatalf("status %q", st)
	}
	if r := rescue(t, wt, "t1", "safe", "", "0", "", "", ""); r.Result != RescueFailed || !strings.Contains(r.Why, n) {
		t.Fatalf("nested: %+v", r)
	}
	if err := os.RemoveAll(filepath.Join(wt, "vendor")); err != nil {
		t.Fatal(err)
	}
	write(t, wt, "a.go", "package a // changed\n")
	if r := rescue(t, wt, "t1", "safe", "", "0", "", "", ""); r.Result != RescueUsed || r.Ref != "" {
		t.Fatalf("dirty: %+v", r)
	}
	run(t, wt, "git", "checkout", "-q", "--", "a.go")
	r := rescue(t, wt, "t1", "safe", "", "0", "", "", "")
	if r.Result != RescueReady || r.Ref != "" {
		t.Fatalf("clean: %+v", r)
	}
	if d := rescue(t, wt, "t1", "drop", "", "0", "", r.Mark, "0"); d.Result != RescueRemoved || !gone(t, wt) {
		t.Fatalf("drop: %+v", d)
	}
}

// A lock not fleet's own keeps the worktree, its reason as it was; fleet's
// does not.
func TestRescueScriptKeepsAWorktreeLockedByOthers(t *testing.T) {
	t.Parallel()
	_, repo, wt := gitRepo(t)
	run(t, repo, "git", "worktree", "unlock", wt)
	run(t, repo, "git", "worktree", "lock", "--reason", "do not touch", wt)
	r := rescueAll(t, wt, "t1", nil)
	if r.Result != RescuePendingReview || !strings.Contains(r.Why, "locked: do not touch") || gone(t, wt) {
		t.Fatalf("got %+v", r)
	}
	if out := run(t, repo, "git", "worktree", "list", "--porcelain"); !strings.Contains(out, "locked do not touch") {
		t.Fatalf("the lock changed:\n%s", out)
	}
	run(t, repo, "git", "worktree", "unlock", wt)
	run(t, repo, "git", "worktree", "lock", "--reason", "fleet fleet/agent-01/x", wt)
	if r := rescueAll(t, wt, "t1", nil); r.Result != RescueRemoved {
		t.Fatalf("fleet's lock: %+v", r)
	}
}

// A path with a control character is never pushed, whatever its name says
// once split: foo⏎.env stays out, and keeps the worktree for review.
func TestRescueScriptNeverPushesAPathWithAControlCharacter(t *testing.T) {
	t.Parallel()
	remote, _, wt := gitRepo(t)
	write(t, wt, "foo\n.env", "TOKEN=not-for-a-remote\n")
	write(t, wt, "big\nx", strings.Repeat("x", 2048))
	write(t, wt, "ok.go", "package a\n")
	r := rescue(t, wt, "t1", "rescue", "", "0", "1024", "", "")
	if r.Result != RescuePendingReview || !rescueRef.MatchString(r.Ref) || !strings.Contains(r.Why, "foo?.env") {
		t.Fatalf("got %+v", r)
	}
	if files := run(t, remote, "git", "ls-tree", "-r", "--name-only", r.Ref); files != "README\na.go\nok.go" {
		t.Fatalf("the rescue holds %q", files)
	}
	if gone(t, wt) {
		t.Fatal("removed")
	}
}

// An ignored file on the deny-list written since the worktree was made
// keeps it for review whichever ignore file hides it: .git/info/exclude,
// or the global one.
func TestRescueScriptReviewsDenyListedFilesHiddenByAnyIgnoreFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hide func(t *testing.T, repo string) []string
	}{
		{name: "info/exclude", hide: func(t *testing.T, repo string) []string {
			write(t, filepath.Join(repo, ".git", "info"), "exclude", ".env\n")
			return nil
		}},
		{name: "global", hide: func(t *testing.T, repo string) []string {
			cfg := t.TempDir()
			if err := os.MkdirAll(filepath.Join(cfg, "git"), 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(cfg, "git"), "ignore", ".env\n")
			return []string{"XDG_CONFIG_HOME=" + cfg}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, repo, wt := gitRepo(t)
			env := tc.hide(t, repo)
			time.Sleep(20 * time.Millisecond)
			write(t, wt, ".env", "TOKEN=not-for-a-remote\n")
			cmd := exec.Command("git", "status", "--porcelain")
			cmd.Dir, cmd.Env = wt, append(os.Environ(), env...)
			if out, _ := cmd.Output(); len(out) != 0 {
				t.Fatalf("not ignored: %q", out)
			}
			cmd = exec.Command("sh", "-c", RescueScript, "sh", wt, "t1", "rescue", "", "0", "", "", "", "")
			cmd.Env = append(os.Environ(), env...)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			r, err := ParseRescue(out)
			if err != nil || r.Result != RescuePendingReview || !strings.Contains(r.Why, ".env") {
				t.Fatalf("got %+v, %v", r, err)
			}
		})
	}
}

// busy reads every process's cwd it can. One it cannot (ssh-agent:
// non-dumpable, its own session) is no use of the worktree; one in a claude
// process's session is.
func TestRescueScriptBusyFailsClosedOnlyInAClaudeSession(t *testing.T) {
	t.Parallel()
	proc := func(t *testing.T, root, pid, comm, cwd, session string) {
		t.Helper()
		d := filepath.Join(root, pid)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, d, "comm", comm+"\n")
		write(t, d, "status", "Name:\t"+comm+"\nState:\tS (sleeping)\n")
		write(t, d, "stat", pid+" ("+comm+") S 1 "+session+" "+session+" 0 -1\n")
		if cwd != "" {
			if err := os.Symlink(cwd, filepath.Join(d, "cwd")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		procs  func(t *testing.T, root, wt string)
		result string
	}{
		{name: "ssh-agent, unreadable", result: RescueRemoved, procs: func(t *testing.T, root, wt string) {
			proc(t, root, "200", "claude", "/work", "200")
			proc(t, root, "300", "ssh-agent", "", "300")
		}},
		{name: "unreadable, in a claude session", result: RescueUsed, procs: func(t *testing.T, root, wt string) {
			proc(t, root, "200", "claude", "/work", "200")
			proc(t, root, "201", "sudo", "", "200")
		}},
		{name: "readable, in it", result: RescueUsed, procs: func(t *testing.T, root, wt string) {
			proc(t, root, "400", "go", filepath.Join(wt, "internal"), "400")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, wt := gitRepo(t)
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/", filepath.Join(root, "self", "cwd")); err != nil {
				t.Fatal(err)
			}
			tc.procs(t, root, wt)
			r := rescue(t, wt, "t1", "rescue", "", "0", "", "", "")
			cmd := exec.Command("sh", "-c", RescueScript, "sh", wt, "t1", "drop", "", "0", "", r.Mark, "0")
			cmd.Env = append(os.Environ(), "FLEET_TEST_PROC="+root)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			d, err := ParseRescue(out)
			if err != nil || d.Result != tc.result {
				t.Fatalf("got %+v, %v", d, err)
			}
		})
	}
}

// A real non-dumpable process in a session of its own, as ssh-agent is,
// whose cwd nobody but root can read, does not keep the worktree.
func TestRescueScriptIgnoresANonDumpableAgent(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	_, _, wt := gitRepo(t)
	cmd := exec.Command(py, "-c", "import ctypes,time; ctypes.CDLL(None).prctl(4,0,0,0,0); print('', flush=True); time.sleep(60)")
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Readlink("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cwd"); err == nil {
		t.Skip("its cwd is readable here")
	}
	if r := rescueAll(t, wt, "t1", nil); r.Result != RescueRemoved {
		t.Fatalf("got %+v", r)
	}
}
