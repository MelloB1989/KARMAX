package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The ledger outlives fleet.yaml: an agent it names may be configured no more.
// fleetd's own box function gives nil for one, as here.
func TestAnAgentOfTheLedgerThatFleetYamlHasNot(t *testing.T) {
	t.Parallel()
	const gone = "agent-77"
	const wt = "/work/wt/repo.agent-77-x"
	set := func(t *testing.T) *Fleet {
		f, boxes, out := newSlots(t)
		f, err := New(f.cfg, f.db, func(name string) Box {
			if b := boxes[name]; b != nil {
				return b
			}
			return nil // not a nil *box
		}, out, out)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Shutdown)
		now := time.Now()
		if err := f.db.OpenTask("t1", gone, "operator", now); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.AddTaskWorktree(ledger.TaskWorktree{Task: "t1", Agent: gone, Path: wt, Recorded: now}); err != nil {
			t.Fatal(err)
		}
		if err := f.db.WorktreeLeave("t1", wt, "in use"); err != nil {
			t.Fatal(err)
		}
		return f
	}
	ctx := context.Background()
	t.Run("cleanup", func(t *testing.T) {
		f := set(t)
		f.closeGone(ctx, time.Now())
		if r, _ := f.db.WorktreeAt(wt); r == nil {
			t.Error("the row was closed, though nobody could look")
		}
	})
	t.Run("release --drop", func(t *testing.T) {
		f := set(t)
		if err := f.db.CloseTask("t1", time.Now(), "done", "", ""); err != nil {
			t.Fatal(err)
		}
		rel, err := f.ReleaseWorktrees(ctx, "t1", true, time.Now())
		if err != nil || len(rel) != 1 || rel[0].Result != "failed" {
			t.Errorf("%+v %v", rel, err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		if err := set(t).Cancel(ctx, "t1", "operator", "", time.Now()); !errors.Is(err, errNoBox) {
			t.Errorf("%v", err)
		}
	})
	t.Run("assign", func(t *testing.T) {
		if err := set(t).assign(gone, "t1", "operator", time.Now()); err == nil {
			t.Error("assigned to nobody")
		}
	})
}

// A panic beside a cleanup pass skips that agent, and holds no lock of it.
func TestAPanicInACleanupPassSkipsItsAgent(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	f.cleanIn = func(_ context.Context, worker, _ string, _ ...string) ([]byte, error) {
		if worker == "agent-01" {
			panic("a fault")
		}
		return nil, nil
	}
	rep, err := f.Cleanup(context.Background(), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	why := map[string]string{}
	for _, s := range rep.Skipped {
		why[s.Where] = s.Why
	}
	if why["agent-01"] == "" || why["agent-02"] != "" {
		t.Errorf("skipped %+v", rep.Skipped)
	}
	mu := f.wtLock("agent-01")
	if !mu.TryLock() {
		t.Fatal("its worktrees are locked for good")
	}
	mu.Unlock()
}
