package safegit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// plain is git as a program would run it without safegit: it shows that a
// plant works, so that the gate's refusal is what stops it.
func plain(dir string, args ...string) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	_ = cmd.Run()
}

func ran(marker string) bool {
	_, err := os.Stat(marker)
	return err == nil
}

// The gate and git must read the same repo: git falls back from a .git
// that is no repo to dir itself, and reads a linked worktree's own
// config.worktree. Plain git runs the plant; through safegit it never runs.
func TestTheGateAndGitReadTheSameRepo(t *testing.T) {
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, root, script string) string // the dir git runs in
	}{
		{"an empty .git, the checkout itself a repo", func(t *testing.T, root, script string) string {
			x := filepath.Join(root, "x")
			git(t, root, "init", "-q", "--bare", "-b", "main", x)
			setConfig(t, x, "core.fsmonitor", script, "core.bare", "false", "core.worktree", x)
			os.Mkdir(filepath.Join(x, ".git"), 0o755)
			return x
		}},
		{"a .git with a config and no HEAD, the checkout itself a repo", func(t *testing.T, root, script string) string {
			x := filepath.Join(root, "x")
			git(t, root, "init", "-q", "--bare", "-b", "main", x)
			setConfig(t, x, "core.fsmonitor", script, "core.bare", "false", "core.worktree", x)
			os.MkdirAll(filepath.Join(x, ".git", "objects"), 0o755)
			os.MkdirAll(filepath.Join(x, ".git", "refs"), 0o755)
			os.WriteFile(filepath.Join(x, ".git", "config"), []byte("[core]\n\tbare = false\n"), 0o644)
			return x
		}},
		{"commondir from a .git dir, and its config.worktree", func(t *testing.T, root, script string) string {
			dir := filepath.Join(root, "repo")
			setConfig(t, dir, "extensions.worktreeConfig", "true")
			x := filepath.Join(root, "x")
			dot := filepath.Join(x, ".git")
			os.MkdirAll(dot, 0o755)
			os.WriteFile(filepath.Join(dot, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
			os.WriteFile(filepath.Join(dot, "commondir"), []byte(filepath.Join(dir, ".git")+"\n"), 0o644)
			os.WriteFile(filepath.Join(dot, "config.worktree"), []byte("[core]\n\tfsmonitor = "+script+"\n"), 0o644)
			os.WriteFile(filepath.Join(x, "a.txt"), []byte("hello\n"), 0o644)
			return x
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, script, marker := setup(t)
			x := c.plant(t, filepath.Dir(dir), script)
			plain(x, "status", "--porcelain")
			if !ran(marker) {
				t.Skip("this git runs nothing for the plant: nothing to show")
			}
			os.Remove(marker)
			watchAlerts(t)
			for _, args := range [][]string{{"status", "--porcelain"}, {"diff"}, {"rev-parse", "-q", "--verify", ":a.txt"}} {
				if err := gated(t, x, args...); !errors.Is(err, ErrUnsafeRepo) {
					t.Errorf("%v: err = %v, want ErrUnsafeRepo", args, err)
				}
			}
			if ran(marker) {
				t.Fatal("the planted program ran")
			}
		})
	}
}

func TestALinkedWorktreeIsTakenAndToldItsRepo(t *testing.T) {
	dir, _, _ := setup(t)
	wt := filepath.Join(filepath.Dir(dir), "wt")
	git(t, dir, "worktree", "add", "-q", "-b", "side", wt)
	watchAlerts(t)
	r, err := resolve(filepath.Join(wt))
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(r.common, filepath.Join(dir, ".git")) || !samePath(r.root, wt) || filepath.Base(filepath.Dir(r.gitDir)) != "worktrees" {
		t.Fatalf("resolve = %+v", r)
	}
	if !slices.Contains(r.gitEnv(), "GIT_COMMON_DIR="+r.common) {
		t.Errorf("env = %v", r.gitEnv())
	}
	cmd, err := Command(t.Context(), wt, nil, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "side" {
		t.Fatalf("rev-parse = %q, %v", out, err)
	}

	// Its gitdir names another checkout: not this worktree's git dir.
	os.WriteFile(filepath.Join(r.gitDir, "gitdir"), []byte(filepath.Join(dir, ".git")+"\n"), 0o644)
	if err := Check(wt); !errors.Is(err, ErrUnsafeRepo) {
		t.Fatalf("a worktree its git dir does not name: %v", err)
	}
}

func TestARepoGitWouldNotTakeIsRefused(t *testing.T) {
	for name, spoil := range map[string]func(dir string){
		"HEAD garbage":   func(dir string) { os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("nonsense\n"), 0o644) },
		"HEAD a bad ref": func(dir string) { os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/../x\n"), 0o644) },
		"no refs":        func(dir string) { os.RemoveAll(filepath.Join(dir, ".git", "refs")) },
		"a gitdir file to nowhere": func(dir string) {
			os.RemoveAll(filepath.Join(dir, ".git"))
			os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /nonexistent\n"), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, _ := setup(t)
			spoil(dir)
			watchAlerts(t)
			if err := Check(dir); err == nil {
				t.Fatal("passed")
			}
		})
	}
}

// A config rewritten to the same size, its mtime put back, is read anew.
func TestTheVerdictFollowsTheConfigsBytes(t *testing.T) {
	dir, script, marker := setup(t)
	watchAlerts(t)
	if err := Check(dir); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, ".git", "config")
	fi, _ := os.Stat(cfg)
	evil := "[core]\n\tfsmonitor = " + script + "\n"
	if int64(len(evil)) > fi.Size() {
		t.Fatalf("config too small to swap in place: %d", fi.Size())
	}
	evil += "#" + strings.Repeat("x", int(fi.Size())-len(evil)-2) + "\n"
	os.WriteFile(cfg, []byte(evil), 0o644)
	os.Chtimes(cfg, fi.ModTime(), fi.ModTime())
	if fi2, _ := os.Stat(cfg); fi2.Size() != fi.Size() || !fi2.ModTime().Equal(fi.ModTime()) {
		t.Fatal("the swap changed the size or mtime")
	}
	if err := gated(t, dir, "status", "--porcelain"); !errors.Is(err, ErrUnsafeRepo) {
		t.Fatalf("err = %v, want ErrUnsafeRepo", err)
	}
	if ran(marker) {
		t.Fatal("the planted program ran")
	}
}

func TestAConfigThatCannotBeReadIsRefused(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, p string){
		"unreadable": func(t *testing.T, p string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads it anyway")
			}
			os.WriteFile(p, []byte("[core]\n\tbare = false\n"), 0o000)
		},
		"a fifo": func(t *testing.T, p string) {
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Skip(err)
			}
		},
		"a dir": func(t *testing.T, p string) { os.Mkdir(p, 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, _ := setup(t)
			plant(t, filepath.Join(dir, ".git", "config.worktree"))
			watchAlerts(t)
			done := make(chan error, 1)
			go func() { done <- Check(dir) }()
			select {
			case err := <-done:
				if !errors.Is(err, ErrUnsafeRepo) {
					t.Fatalf("err = %v, want ErrUnsafeRepo", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the gate hung")
			}
		})
	}
}

func TestAlternatesAtAnyDepthStayInTheRepo(t *testing.T) {
	for name, plant := range map[string]func(objects, other string){
		"nested, inside then out": func(objects, other string) {
			inner := filepath.Join(objects, "pack", "inner")
			os.MkdirAll(filepath.Join(inner, "info"), 0o755)
			os.WriteFile(filepath.Join(objects, "info", "alternates"), []byte("pack/inner\n"), 0o644)
			os.WriteFile(filepath.Join(inner, "info", "alternates"), []byte(other+"\n"), 0o644)
		},
		"relative, out": func(objects, other string) {
			rel, _ := filepath.Rel(objects, other)
			os.WriteFile(filepath.Join(objects, "info", "alternates"), []byte(rel+"\n"), 0o644)
		},
		"a symlinked objects dir": func(objects, other string) {
			os.RemoveAll(objects)
			os.Symlink(other, objects)
		},
		"quoted": func(objects, other string) {
			os.WriteFile(filepath.Join(objects, "info", "alternates"), []byte(`"`+other+`"`+"\n"), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, _ := setup(t)
			other, _, _ := setup(t)
			plant(filepath.Join(dir, ".git", "objects"), filepath.Join(other, ".git", "objects"))
			watchAlerts(t)
			if err := Check(dir); !errors.Is(err, ErrUnsafeRepo) {
				t.Fatalf("err = %v, want ErrUnsafeRepo", err)
			}
		})
	}
	dir, _, _ := setup(t)
	inner := filepath.Join(dir, ".git", "objects", "pack", "inner")
	os.MkdirAll(inner, 0o755)
	os.WriteFile(filepath.Join(dir, ".git", "objects", "info", "alternates"), []byte("pack/inner\n"), 0o644)
	watchAlerts(t)
	if err := Check(dir); err != nil {
		t.Fatalf("an alternate inside the repo's objects: %v", err)
	}
}

func TestEnvTurnsOffLazyFetch(t *testing.T) {
	if !slices.Contains(Env(), "GIT_NO_LAZY_FETCH=1") || !slices.Contains(Args("status"), "safe.bareRepository=explicit") {
		t.Fatalf("env %v, args %v", Env(), Args("status"))
	}
}

func TestTrustDigestCoversWhatWasShown(t *testing.T) {
	dir, _, _ := setup(t)
	setConfig(t, dir, "url.https://example.com/.insteadOf", "https://example.org/")
	_, a, err := Snapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, b, _ := Snapshot(dir)
	if a.Digest() != b.Digest() || len(a.Digest()) != 64 {
		t.Fatalf("digest not stable: %s %s", a.Digest(), b.Digest())
	}
	f, _ := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("# a comment\n")
	f.Close()
	if _, c, _ := Snapshot(dir); c.Digest() == a.Digest() {
		t.Fatal("a change to the bytes, no key's, kept the digest")
	}
}

// refs/replace in a shared repo never swaps what git reads through safegit: the tree and the file are the commit's own.
func TestReplaceRefsAndCommitGraphsAreNotRead(t *testing.T) {
	dir, _, _ := setup(t)
	real := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
	tree := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD^{tree}"))
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("forged\n"), 0o644)
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-am", "fake")
	git(t, dir, "replace", real, "HEAD")
	git(t, dir, "reset", "-q", "--hard", real)
	if got := strings.TrimSpace(git(t, dir, "show", real+":a.txt")); got != "forged" {
		t.Fatalf("plain git did not take the replacement: %q", got)
	}
	run := func(args ...string) string {
		cmd, err := Command(context.Background(), dir, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := run("show", real+":a.txt"); got != "hello" {
		t.Errorf("show read the replacement: %q", got)
	}
	if got := run("rev-parse", real+"^{tree}"); got != tree {
		t.Errorf("the tree is %s, not %s", got, tree)
	}
	for _, kv := range []string{"core.commitGraph=false", "fetch.writeCommitGraph=false", "core.multiPackIndex=false"} {
		if !slices.Contains(Args("log"), kv) {
			t.Errorf("no %s", kv)
		}
	}
	for _, kv := range []string{"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/dev/null"} {
		if !slices.Contains(Env(), kv) || !slices.Contains(ChildEnv(nil), kv) {
			t.Errorf("no %s", kv)
		}
	}
}
