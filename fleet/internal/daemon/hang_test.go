package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/cleanup"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
	"github.com/MelloB1989/karmax/fleet/internal/target"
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

// shellBox runs what fleetd runs in a container here. Its client is docker's:
// cut off, it leaves what it started running.
type shellBox struct {
	*box
	argv chan []string // when set, what was asked, and nothing runs
}

func (b shellBox) Rsh(ctx context.Context, argv []string, _ io.Reader, out io.Writer) (target.Result, error) {
	if b.argv != nil {
		b.argv <- argv
		return target.Result{Exit: 124}, nil
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	var got, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &got, &errb
	if err := cmd.Start(); err != nil {
		return target.Result{}, err
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = cmd.Wait() }()
	select {
	case <-ctx.Done():
		return target.Result{}, ctx.Err()
	case <-done:
		_, _ = out.Write(got.Bytes())
		return target.Result{Exit: cmd.ProcessState.ExitCode(), Stderr: errb.String()}, nil
	}
}

func inShell(t *testing.T, argv chan []string) *Fleet {
	t.Helper()
	f, _ := newPool(t)
	f.cleanLock = filepath.Join(t.TempDir(), "lock")
	f.box = func(string) Box { return shellBox{&box{}, argv} }
	return f
}

// A script in a container is given less time there than its client has here,
// and none when too little is left; the two that delete take the lock.
func TestAContainersScriptEndsBeforeItsClient(t *testing.T) {
	t.Parallel()
	argv := make(chan []string, 1)
	f := inShell(t, argv)
	for script, alone := range map[string]bool{cleanup.Script: true, agent.RescueScript: true, agent.SessionUsingScript: false} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		_, err := f.cleanBox(ctx, "agent-01", script, "x")
		cancel()
		if !ranOver(err) || !strings.Contains(err.Error(), "did not end in") {
			t.Errorf("exit 124: %v", err)
		}
		got := <-argv
		if (got[0] == "flock") != alone {
			t.Errorf("alone %v, ran %q", alone, got[:4])
		}
		i := slices.Index(got, "timeout")
		if i < 0 || i+3 >= len(got) {
			t.Fatalf("no time limit: %q", got[:4])
		}
		if s, _ := strconv.Atoi(got[i+3]); s < 200 || s > 240 {
			t.Errorf("%d s in the container, of 300 here", s)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), boxSlack)
	defer cancel()
	if _, err := f.cleanBox(ctx, "agent-01", agent.RescueScript, "x"); !ranOver(err) || len(argv) != 0 {
		t.Errorf("started with no time left: %v", err)
	}
}

// Past its limit the script ends in the container, and what it runs with it.
func TestAContainersScriptIsStoppedThere(t *testing.T) {
	t.Parallel()
	f := inShell(t, nil)
	dir := t.TempDir()
	at := time.Now()
	out, _, err := f.runLimited(context.Background(), "agent-01", time.Second, true, `echo first; sh -c 'sleep 4; touch "$1/later"' sh "$1"; touch "$1/later"`, dir)
	if !ranOver(err) || string(out) != "first\n" || time.Since(at) > 3500*time.Millisecond {
		t.Errorf("%q %v after %v", out, err, time.Since(at))
	}
	time.Sleep(4500*time.Millisecond - time.Since(at))
	if exists(filepath.Join(dir, "later")) {
		t.Error("it went on")
	}
}

// A script whose client was cut off still runs in the container: none that
// deletes starts beside it, whichever fleetd asks, until it is done.
func TestNoSecondCleanupBesideOneCutOff(t *testing.T) {
	t.Parallel()
	f := inShell(t, nil)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, _, err := f.runLimited(ctx, "agent-01", time.Minute, true, `while [ ! -e "$1/end" ]; do sleep 0.05; done`, dir); err == nil {
		t.Fatal("its client was not cut off")
	}
	rescue := func() (agent.Rescue, error) {
		return f.rescue(context.Background(), "agent-01", filepath.Join(dir, "none"), "t1", "rescue", time.Time{}, "", false, "", "")
	}
	if _, err := rescue(); !errors.Is(err, errStillCleaning) {
		t.Errorf("a second one beside it: %v", err)
	}
	if _, err := f.cleanBox(context.Background(), "agent-01", heldGoneScript, dir); err != nil {
		t.Errorf("one that only looks: %v", err)
	}
	put(t, dir, "end", "")
	for i := 0; ; i++ {
		res, err := rescue()
		if err == nil && res.Result == agent.RescueGone {
			return
		}
		if i == 100 {
			t.Fatalf("after it ended: %+v %v", res, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A removal cut off loses no rescue: its ref is recorded before the removal
// starts, and stays named when what is left is rescued again.
func TestARescueIsRecordedBeforeTheRemoval(t *testing.T) {
	// Not parallel: rescueLocally sets safegit.Configure, which is process-wide.
	f, _, _ := newSlots(t)
	rescueLocally(t, f)
	remote, repo := gitRepos(t)
	wt := filepath.Join(t.TempDir(), "repo.agent-01-x")
	worktree(t, repo, wt, "fleet/agent-01/x")
	put(t, wt, "a.go", "package a // half done\n")
	now := time.Now()
	_ = f.db.OpenTask("t1", "agent-01", "operator", now.Add(-10*time.Minute))
	_ = f.db.CloseTask("t1", now.Add(-time.Minute), "done", "fleet/agent-01/x", "")
	if _, err := f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t1", Agent: "agent-01", Path: wt, Branch: "fleet/agent-01/x", Recorded: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	row := func() ledger.TaskWorktree {
		rows, err := f.db.TaskWorktrees("t1")
		if err != nil || len(rows) != 1 {
			t.Fatalf("%+v %v", rows, err)
		}
		return rows[0]
	}
	in, cut := f.cleanIn, true
	f.cleanIn = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
		if script == agent.RescueScript && args[2] == "drop" && cut {
			cut = false
			if row().RescuedRef == "" {
				t.Error("the removal starts and the ledger has no ref")
			}
			put(t, wt, "a.go", "") // what is left is not what was rescued
			return nil, context.DeadlineExceeded
		}
		return in(ctx, worker, script, args...)
	}
	f.removeTaskWorktree(context.Background(), row(), now)
	first := row()
	if first.RescuedRef == "" || !first.Removed.IsZero() {
		t.Fatalf("after the cut: %+v", first)
	}
	f.removeTaskWorktree(context.Background(), row(), now)
	last := row()
	if last.Removed.IsZero() || exists(wt) || last.RescuedRef == first.RescuedRef || !strings.Contains(last.Why, first.RescuedRef) {
		t.Errorf("removed at last: %+v, first %s", last, first.RescuedRef)
	}
	for _, ref := range []string{first.RescuedRef, last.RescuedRef} {
		sh(t, remote, "git", "rev-parse", "--verify", ref)
	}
	if evs := eventsOf(t, f, "fleet.worktree.rescued"); len(evs) != 2 || !strings.Contains(evs[0].Detail+evs[1].Detail, first.RescuedRef) {
		t.Errorf("events %+v", evs)
	}
}
