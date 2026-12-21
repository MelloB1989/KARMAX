package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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

func gone(t *testing.T, wt string) bool {
	t.Helper()
	_, err := os.Stat(wt)
	return os.IsNotExist(err)
}

func TestRescueScript(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mess   func(t *testing.T, wt string)
		result string
		ref    string
	}{
		{name: "clean is removed", mess: func(*testing.T, string) {}, result: RescueRemoved},
		{name: "dirty is rescued, then removed", mess: func(t *testing.T, wt string) {
			write(t, wt, "a.go", "package a // changed\n")
			write(t, wt, "new.go", "package a\n")
		}, result: RescueRescued, ref: "refs/fleet/rescue/t1/1"},
		{name: "unpushed is pushed, then removed", mess: func(t *testing.T, wt string) {
			write(t, wt, "b.go", "package a\n")
			run(t, wt, "git", "add", "-A")
			run(t, wt, "git", "commit", "-qm", "more")
		}, result: RescueRescued, ref: "refs/heads/fleet/agent-01/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, repo, wt := gitRepo(t)
			tc.mess(t, wt)
			head := run(t, wt, "git", "rev-parse", "HEAD")
			if r := rescue(t, wt, "t1", "1", "", "1", "0"); !strings.HasPrefix(r.Result, "would-") {
				t.Fatalf("dry run: %+v", r)
			}
			if gone(t, wt) {
				t.Fatal("the dry run removed it")
			}
			r := rescue(t, wt, "t1", "1", "", "0", "0")
			if r.Result != tc.result || r.Ref != tc.ref {
				t.Fatalf("got %+v, want %s %q", r, tc.result, tc.ref)
			}
			if !gone(t, wt) {
				t.Fatal("still there")
			}
			// The branch stays, and the remote has every commit.
			if got := run(t, repo, "git", "rev-parse", "fleet/agent-01/x"); got != head {
				t.Fatalf("branch at %s, want %s", got, head)
			}
			if got := run(t, remote, "git", "rev-parse", "fleet/agent-01/x"); got != head {
				t.Fatalf("remote branch at %s, want %s", got, head)
			}
			if tc.ref == "refs/fleet/rescue/t1/1" {
				snap := run(t, remote, "git", "rev-parse", tc.ref)
				if p := run(t, remote, "git", "rev-parse", snap+"^"); p != head {
					t.Fatalf("snapshot's parent %s, want %s", p, head)
				}
				if body := run(t, remote, "git", "show", snap+":new.go"); body != "package a" {
					t.Fatalf("new.go in the snapshot: %q", body)
				}
			}
		})
	}
}

// A push that fails keeps the worktree, as it was; the next try rescues it.
func TestRescueScriptKeepsWhatCannotBePushed(t *testing.T) {
	remote, repo, wt := gitRepo(t)
	write(t, wt, "a.go", "package a // changed\n")
	run(t, repo, "git", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "nowhere.git"))
	r := rescue(t, wt, "t1", "1", "", "0", "0")
	if r.Result != RescuePending || r.Ref != "refs/fleet/rescue/t1/1" {
		t.Fatalf("got %+v", r)
	}
	if gone(t, wt) {
		t.Fatal("removed with its work unpushed")
	}
	if st := run(t, wt, "git", "status", "--porcelain"); st != "M a.go" {
		t.Fatalf("the worktree changed: %q", st)
	}
	run(t, repo, "git", "remote", "set-url", "origin", remote)
	if r := rescue(t, wt, "t1", "1", "", "0", "0"); r.Result != RescueRescued {
		t.Fatalf("retry: %+v", r)
	}
	if !gone(t, wt) {
		t.Fatal("still there after the retry")
	}
	run(t, remote, "git", "rev-parse", "--verify", "refs/fleet/rescue/t1/1")
}

// A worktree changed after its task ended is in use again: left alone.
func TestRescueScriptLeavesAWorktreeInUse(t *testing.T) {
	_, _, wt := gitRepo(t)
	write(t, wt, "a.go", "package a // changed\n")
	if r := rescue(t, wt, "t1", "1", "", "0", "1000"); r.Result != RescueUsed {
		t.Fatalf("got %+v", r)
	}
	if gone(t, wt) {
		t.Fatal("removed")
	}
	if r := rescue(t, filepath.Join(wt, "nope"), "t1", "1", "", "0", "0"); r.Result != RescueGone {
		t.Fatalf("missing: %+v", r)
	}
}

// The rescue goes to the worktree's repository's origin, whatever the
// branch's own remote is.
func TestRescueScriptPushesToTheReposOrigin(t *testing.T) {
	remote, repo, wt := gitRepo(t)
	run(t, repo, "git", "remote", "add", "other", filepath.Join(t.TempDir(), "nowhere.git"))
	run(t, repo, "git", "config", "branch.fleet/agent-01/x.remote", "other")
	run(t, repo, "git", "config", "branch.fleet/agent-01/x.pushRemote", "other")
	write(t, wt, "a.go", "package a // changed\n")
	if r := rescue(t, wt, "t1", "1", "", "0", "0"); r.Result != RescueRescued || !strings.Contains(r.Why, "pushed to origin") {
		t.Fatalf("got %+v", r)
	}
	run(t, remote, "git", "rev-parse", "--verify", "refs/fleet/rescue/t1/1")
}
