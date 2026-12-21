package safegit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// plantNested makes a repo in root with a nested repo n committed as a
// gitlink that .gitmodules says never to ignore; n's own config names a
// clean filter that runs script, on a file that git must hash.
func plantNested(t *testing.T, root, script string) string {
	t.Helper()
	dir, n := filepath.Join(root, "outer"), filepath.Join(root, "outer", "n")
	commit := func(dir, msg string) {
		git(t, dir, "add", "-A")
		git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", msg)
	}
	git(t, root, "init", "-q", "-b", "main", dir)
	write(t, filepath.Join(dir, "a.txt"), "hello\n")
	commit(dir, "one")
	git(t, dir, "init", "-q", "-b", "main", n)
	write(t, filepath.Join(n, ".gitattributes"), "* filter=x\n")
	write(t, filepath.Join(n, "f"), "hello\n")
	commit(n, "n")
	git(t, dir, "add", "n")
	write(t, filepath.Join(dir, ".gitmodules"), "[submodule \"n\"]\n\tpath = n\n\turl = ./n\n\tignore = none\n")
	commit(dir, "sub")
	setConfig(t, n, "filter.x.clean", "sh -c '"+script+"; cat'")
	write(t, filepath.Join(n, "f"), "jello\n") // the same size: git hashes it, through the filter
	later := time.Now().Add(10 * time.Second)
	if err := os.Chtimes(filepath.Join(n, "f"), later, later); err != nil {
		t.Fatal(err)
	}
	return dir
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// On this host, a repo with a nested repo whose config names a program is
// refused for every command that reads the work tree.
func TestANestedReposFilterIsRefusedOnTheHost(t *testing.T) {
	Configure(Options{})
	root := t.TempDir()
	marker := filepath.Join(root, "ran")
	dir := plantNested(t, root, "touch "+marker)
	for _, args := range [][]string{{"status", "--porcelain"}, {"diff", "--stat"}, {"add", "-A"}} {
		_, err := Command(context.Background(), dir, nil, args...)
		if !errors.Is(err, ErrUnsafeRepo) {
			t.Errorf("%v: %v, want the repo refused", args, err)
		}
	}
	if err := gated(t, dir, "log", "-1"); err != nil {
		t.Errorf("log, which reads no work tree: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the nested repo's filter ran")
	}
}

func TestACleanNestedRepoPasses(t *testing.T) {
	Configure(Options{})
	root := t.TempDir()
	dir := plantNested(t, root, "true")
	git(t, filepath.Join(dir, "n"), "config", "--unset", "filter.x.clean")
	if err := gated(t, dir, "status", "--porcelain"); err != nil {
		t.Fatal(err)
	}
}

func TestHostWrites(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"update-ref", "refs/x", "HEAD"}, true},
		{[]string{"-c", "a=b", "symbolic-ref", "HEAD"}, true},
		{[]string{"worktree", "remove", "-f", "-f", "x"}, true},
		{[]string{"worktree", "prune"}, true},
		{[]string{"worktree", "add", "x"}, false},
		{[]string{"status"}, false},
		{[]string{"add", "-A"}, false},
		{[]string{"commit-tree", "t"}, false},
		{[]string{"-c", "update-ref"}, false},
	} {
		if got := hostWrite(c.args); got != c.want {
			t.Errorf("hostWrite(%v) = %v", c.args, got)
		}
	}
}

func TestUntrustedIsUnderARoot(t *testing.T) {
	o := Options{Untrusted: []string{"/srv/code"}}
	for _, c := range []struct {
		r    repo
		want bool
	}{
		{repo{root: "/srv/code/a", gitDir: "/srv/code/a/.git", common: "/srv/code/a/.git"}, true},
		{repo{root: "/srv/codex/a", gitDir: "/srv/codex/a/.git", common: "/srv/codex/a/.git"}, false},
		{repo{root: "/elsewhere/w", gitDir: "/srv/code/a/.git/worktrees/w", common: "/srv/code/a/.git"}, true},
		{repo{gitDir: "/srv/code/b.git", common: "/srv/code/b.git"}, true},
	} {
		if got := o.untrusted(c.r); got != c.want {
			t.Errorf("untrusted(%+v) = %v", c.r, got)
		}
	}
}

func TestTheHelperRefusesWithoutItsParent(t *testing.T) {
	t.Setenv(helperSock, "")
	if rc := run(t.TempDir(), nil, []string{"status"}); rc != 128 {
		t.Fatalf("run = %d, want 128", rc)
	}
}
