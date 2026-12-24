package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// A git that hangs in one agent's worktree is stopped at its limit: the
// agent's lock is free again, the pass goes on with the other agent's, and
// the log and the event list say so once.
func TestAHungGitHoldsNeitherTheLockNorThePass(t *testing.T) {
	// Not parallel: PATH and safegit's options are the process's.
	f, _, _ := newSlots(t)
	f.cfg.Code = t.TempDir()
	var logged []string
	f.Log = func(format string, a ...any) { logged = append(logged, format) }
	_, repo := gitRepos(t)
	stuck := filepath.Join(f.cfg.Code, ".worktrees", "agent-01", "stuck")
	fine := filepath.Join(f.cfg.Code, ".worktrees", "agent-02", "fine")
	worktree(t, repo, stuck, "fleet/agent-01/stuck")
	worktree(t, repo, fine, "fleet/agent-02/fine")

	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\ncase \"$*\" in *agent-01/stuck*status*) trap '' TERM; while :; do sleep 0.1; done ;; esac\nexec '"+real+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	useGitOptions(t, safegit.Options{Trusted: f.repoTrusted, Protocols: "file:ssh:https", MaxTime: 2 * time.Second})

	cut := time.Now().Add(time.Hour)
	for range 2 {
		items, err, ran := f.cleanSharedCode(context.Background(), []string{"agent-01", "agent-02"}, cut, true)
		if !ran || err == nil || !strings.Contains(err.Error(), "did not end in") {
			t.Fatalf("ran %v, error %v", ran, err)
		}
		if len(items) != 1 || items[0].Path != fine || items[0].Action != fleetapi.CleanupWould {
			t.Fatalf("the pass did not go on with the next: %+v", items)
		}
	}
	if evs := eventsOf(t, f, "fleet.cleanup.stopped"); len(evs) != 1 || !strings.Contains(evs[0].Detail, "git status in "+stuck) {
		t.Errorf("events %+v", evs)
	}
	if len(logged) != 1 {
		t.Errorf("logged %q", logged)
	}

	now := time.Now()
	if _, err := f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t-stuck", Agent: "agent-01", Path: stuck, Recorded: now}); err != nil {
		t.Fatal(err)
	}
	f.removeTaskWorktrees(context.Background(), "agent-01", now, "", nil)
	f.cleanWG.Wait()
	mu := f.wtLock("agent-01")
	if !mu.TryLock() {
		t.Fatal("the agent's worktree lock is still held")
	}
	mu.Unlock()
	if !exists(stuck) {
		t.Error("a worktree git could not look at is gone")
	}
}
