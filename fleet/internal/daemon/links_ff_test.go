package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fleetd never moves the host's checked-out base itself: the agent's
// container does, and one it cannot reach is told in its brief to do it.
func TestBaseFastForwardedInTheContainer(t *testing.T) {
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, canon, work := lp.f, lp.canon, lp.work
	ctx := context.Background()
	if note, err := f.syncOut(ctx, "agent-02", "proj"); note != "" || err != nil {
		t.Fatal(note, err)
	}
	a := linkGit(t, canon, "rev-parse", "main")
	if got := linkGit(t, work, "rev-parse", "main"); got != a {
		t.Fatalf("new checkout's main = %s, want %s, checked out in the container", got, a)
	}

	b := linkCommit(t, canon, "b")
	var ran []string
	f.links.in = func(_ context.Context, worker, _ string, _ ...string) ([]byte, error) {
		ran = append(ran, worker)
		return nil, errors.New("container agent-02 is not running")
	}
	note, err := f.syncOut(ctx, "agent-02", "proj")
	if err != nil || !strings.Contains(note, "your base moved: run git merge --ff-only origin/main in "+work) {
		t.Fatalf("note = %q, %v", note, err)
	}
	if got := linkGit(t, work, "rev-parse", "main", "origin/main"); got != a+"\n"+b || len(ran) != 1 || ran[0] != "agent-02" {
		t.Fatalf("checkout main, origin/main = %q (want %s, %s); container asked: %q", got, a, b, ran)
	}
	if _, err := os.Stat(filepath.Join(work, "b")); !os.IsNotExist(err) {
		t.Fatal("fleetd wrote the checkout's working tree")
	}
}

// A run held while the host's mirror is made is placed again, under the same
// id, by its own assigner through place's ownership check; no one else may
// take the id meanwhile.
func TestHeldRunPlacedAgainByItsAssigner(t *testing.T) {
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	real := filepath.Join(lp.tmp, "bin", "ssh")
	bin := filepath.Join(lp.tmp, "bin2")
	down := filepath.Join(lp.tmp, "down")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.WriteFile(down, nil, 0o644)
	shim := "#!/bin/sh\n[ -e " + down + " ] && { echo 'Connection refused' >&2; exit 255; }\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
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
