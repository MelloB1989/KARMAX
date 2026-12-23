package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// The host's checked-out base is brought up to canonical's in the git
// sandbox, the first checkout included; one checked out dirty is left, and
// the brief says so.
func TestBaseFastForwardedInTheSandbox(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, canon, work := lp.f, lp.canon, lp.work
	ctx := context.Background()
	if note, err := f.syncOut(ctx, "agent-02", "proj"); note != branchRule("agent-02") || err != nil {
		t.Fatal(note, err)
	}
	a := linkGit(t, canon, "rev-parse", "main")
	if got := linkGit(t, work, "rev-parse", "main"); got != a {
		t.Fatalf("new checkout's main = %s, want %s", got, a)
	}

	b := linkCommit(t, canon, "b")
	if note, err := f.syncOut(ctx, "agent-02", "proj"); note != branchRule("agent-02") || err != nil {
		t.Fatal(note, err)
	}
	if got := linkGit(t, work, "rev-parse", "main"); got != b {
		t.Fatalf("checkout main = %s, want %s", got, b)
	}

	if err := os.WriteFile(filepath.Join(work, "dirt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkCommit(t, canon, "c")
	note, err := f.syncOut(ctx, "agent-02", "proj")
	if err != nil || !strings.Contains(note, "checked out dirty in "+work) {
		t.Fatalf("note = %q, %v", note, err)
	}
	if got := linkGit(t, work, "rev-parse", "main"); got != b {
		t.Fatalf("dirty checkout's main moved to %s", got)
	}
}

// The git sandbox is the agents' image through the host's docker socket, hiding what they never see.
func TestGitBoxOnHost(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.f.cfg.HideFromAgents = []string{"secrets"}
	b := lp.f.gitBoxOn("pc2")
	if b.Docker != "docker -H unix:///var/run/docker.sock" || b.Image != lp.f.cfg.Image || len(b.Hide) != 1 || b.Hide[0] != filepath.Join(lp.f.cfg.Code, "secrets") {
		t.Fatalf("box = %+v", b)
	}
}

// A run held while the host's mirror is made is placed again, under the same
// id, by its own assigner through place's ownership check; no one else may
// take the id meanwhile.
func TestHeldRunPlacedAgainByItsAssigner(t *testing.T) {
	// Not parallel: t.Setenv, here and in newLinkedPool.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	real := filepath.Join(lp.tmp, "bin", "ssh")
	bin := filepath.Join(lp.tmp, "bin2")
	down := filepath.Join(lp.tmp, "down")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.WriteFile(down, nil, 0o644)
	shim := "#!/bin/sh\n[ -e " + down + " ] && { echo 'Connection refused' >&2; exit 255; }\nexec " + real + " \"$@\"\n"
	testexec.WriteScript(t, filepath.Join(bin, "ssh"), shim)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	done := make(chan error, 1)
	go func() {
		_, err := f.Run(context.Background(), RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: "karmax", Task: "T1", Queue: 30 * time.Second}, t0)
		done <- err
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if tk, err := f.db.Task("T1"); err == nil && tk.Outcome == "undelivered" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run was never held")
		}
	}
	if _, err := f.Run(context.Background(), RunRequest{Brief: "mine", Repo: "proj", Agent: "agent-02", From: "agent-01", Task: "T1"}, t0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another assigner took the held id: %v", err)
	}
	_ = os.Remove(down)
	if err := <-done; err != nil {
		t.Fatalf("held run, placed again once the mirror was made: %v", err)
	}
	tk, err := f.db.Task("T1")
	if err != nil || tk.Assigner != "karmax" || tk.Agent != "agent-02" || !tk.Closed.IsZero() {
		t.Fatalf("task = %+v %v", tk, err)
	}
	if got := relays(lp.boxes["agent-02"]); len(got) != 1 || !strings.Contains(got[0], "Task T1 from karmax") || strings.Contains(got[0], "mine") {
		t.Errorf("briefs = %q", got)
	}
}
