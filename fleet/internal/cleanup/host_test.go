package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// The test binary serves safegit's helper, as fleetd does: built with -race,
// each helper would sleep a second at a clean exit; GORACE set here says not to.
func TestMain(m *testing.M) {
	if g := os.Getenv("GORACE"); !strings.Contains(g, "atexit_sleep_ms") {
		os.Setenv("GORACE", strings.TrimSpace("atexit_sleep_ms=0 "+g))
	}
	safegit.ServeHelper()
	os.Exit(m.Run())
}

func (tr *tree) local(args []string) []byte {
	tr.t.Helper()
	out, err := Local(context.Background(), args...)
	if err != nil {
		tr.t.Fatalf("local: %v\n%s", err, out)
	}
	return out
}

// A checkout planted under .worktrees whose config names a program: plain
// git runs it, fleetd's runs none, and keeps the checkout.
func TestOnFleetdsMachineAPlantedRepoRunsNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		plant func(tr *tree, x, evil string)
	}{
		{"fsmonitor in .git/config", func(tr *tree, x, evil string) {
			tr.git(tr.root, "init", "-q", "-b", "main", x)
			tr.file(x+"/a", "a\n")
			tr.git(x, "add", "a")
			tr.commit(x, "one")
			tr.git(x, "config", "core.fsmonitor", evil)
		}},
		{"an empty .git, and the checkout itself a repo", func(tr *tree, x, evil string) {
			tr.git(tr.root, "init", "-q", "--bare", "-b", "main", x)
			tr.git(x, "config", "core.fsmonitor", evil)
			tr.git(x, "config", "core.bare", "false")
			tr.git(x, "config", "core.worktree", x)
			tr.mkdir(x + "/.git")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr := newTree(t)
			dir := tr.code + "/.worktrees/agent-05"
			x, marker := filepath.Join(dir, "x"), filepath.Join(tr.root, "ran")
			evil := filepath.Join(tr.root, "evil.sh")
			if err := os.WriteFile(evil, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			c.plant(tr, x, evil)

			tr.run(true, Dirs(tr.cut, true, dir))
			if !exists(marker) {
				t.Skip("this git runs nothing for the plant: nothing to show")
			}
			os.Remove(marker)

			items, err := Parse(tr.local(Dirs(tr.cut, false, dir)))
			if err != nil {
				t.Fatal(err)
			}
			if exists(marker) {
				t.Fatal("the planted program ran on fleetd's machine")
			}
			if it, ok := find(items, x); !ok || it.Action != "kept" || !exists(x) {
				t.Errorf("planted checkout: %+v, want kept", it)
			}
		})
	}
}

// A change core.ignoreCase, core.fileMode or core.checkStat keeps git status
// from showing keeps a checkout, in a container and on fleetd's machine; one
// with the same config and no change goes.
func TestWorkTheConfigHidesIsKept(t *testing.T) {
	t.Parallel()
	for name, clean := range map[string]func(tr *tree, args []string) []fleetapi.CleanupItem{
		"container": func(tr *tree, args []string) []fleetapi.CleanupItem { return tr.run(false, args) },
		"host": func(tr *tree, args []string) []fleetapi.CleanupItem {
			items, err := Parse(tr.local(args))
			if err != nil {
				tr.t.Fatal(err)
			}
			return items
		},
	} {
		t.Run(name, func(t *testing.T) {
			tr := newTree(t)
			tr.file(tr.repo+"/a.go", "package a\n")
			tr.git(tr.repo, "add", "-A")
			tr.commit(tr.repo, "a")
			tr.git(tr.repo, "push", "-q", "origin", "main")
			dir := tr.code + "/.worktrees/agent-05"
			tr.mkdir(dir)
			hour := time.Now().Add(-time.Hour).Truncate(time.Second)
			for _, n := range []string{"case", "mode", "stat", "none"} {
				x := dir + "/" + n
				tr.git(tr.root, "clone", "-q", tr.root+"/remote.git", x)
				tr.git(x, "config", "core.ignoreCase", "true")
				tr.git(x, "config", "core.fileMode", "false")
				tr.git(x, "config", "core.checkStat", "minimal")
				if err := os.Chtimes(x+"/a.go", hour, hour); err != nil {
					t.Fatal(err)
				}
				tr.git(x, "update-index", "--refresh")
			}
			tr.file(dir+"/case/A.GO", "package a // upper\n")
			if err := os.Chmod(dir+"/mode/a.go", 0o755); err != nil {
				t.Fatal(err)
			}
			// By a rename: in place, within the same second, its ctime too
			// would be the same to a git that compares seconds.
			next := tr.root + "/next.go"
			tr.file(next, "package b\n")
			if err := os.Chtimes(next, hour, hour); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, dir+"/stat/a.go"); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"case", "mode", "stat"} {
				if st := tr.git(dir+"/"+n, "status", "--porcelain"); st != "" {
					t.Fatalf("%s: git status shows %q: the test hides nothing", n, st)
				}
			}
			items := clean(tr, Dirs(tr.cut, false, dir))
			for _, n := range []string{"case", "mode", "stat"} {
				if it, ok := find(items, dir+"/"+n); !ok || it.Action != "kept" || !strings.Contains(it.Why, "uncommitted changes") || !exists(dir+"/"+n) {
					t.Errorf("%s: %+v, want kept for uncommitted changes", n, it)
				}
			}
			if exists(dir + "/none") {
				it, _ := find(items, dir+"/none")
				t.Errorf("the unchanged checkout is still there: %+v", it)
			}
		})
	}
}
