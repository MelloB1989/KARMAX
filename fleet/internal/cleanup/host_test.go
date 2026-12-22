package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
