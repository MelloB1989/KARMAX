package daemon

import (
	"context"
	"strings"
	"testing"
)

func TestBranchOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ref, worker string
		want        bool
	}{
		{"refs/heads/fleet/agent-03/x", "agent-03", true},
		{"refs/heads/fleet/agent-03/x", "agent-03:2", true},
		{"refs/heads/fleet/agent-03-2/x", "agent-03:2", true},
		{"refs/heads/fleet/agent-03-2/x", "agent-03", false},
		{"refs/heads/fleet/agent-03-2/x", "agent-03:3", false},
		{"refs/heads/fleet/agent-03-s2/x", "agent-03-s2", true},
		{"refs/heads/fleet/agent-04/x", "agent-03", false},
	} {
		if got := branchOf(c.ref, c.worker); got != c.want {
			t.Errorf("branchOf(%s, %s) = %v", c.ref, c.worker, got)
		}
	}
}

// A remote agent's brief names its branch prefix; a slot's own fleet/<agent>-<slot>/
// branch comes back, the newest becomes its open task's branch, and a recorded
// branch is never replaced. A fleet/ branch named for nobody is a note.
func TestSyncBackRecordsSlotBranch(t *testing.T) {
	// Not parallel: t.Setenv, here and in newLinkedPool.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, canon, work := lp.f, lp.canon, lp.work
	a := f.cfg.Agents["agent-02"]
	a.Slots = 2
	f.cfg.Agents["agent-02"] = a
	ctx := context.Background()
	if note, err := f.syncOut(ctx, "agent-02:2", "proj"); err != nil || note != "Push your work on branches named fleet/agent-02/<topic>: only those come back to canonical." {
		t.Fatalf("note = %q, %v", note, err)
	}
	for task, w := range map[string]string{"T1": "agent-02", "T2": "agent-02:2"} {
		if err := f.db.OpenTask(task, w, "karmax", t0); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetTaskRepo(task, "proj"); err != nil {
			t.Fatal(err)
		}
	}
	branch := func(name, date string) string {
		t.Setenv("GIT_COMMITTER_DATE", date)
		linkGit(t, work, "switch", "-q", "-c", name, "main")
		return linkCommit(t, work, name)
	}
	b := branch("fleet/agent-02-2/b", "2026-01-02T00:00:00Z")
	branch("fleet/agent-02-2/a", "2026-01-01T00:00:00Z")
	branch("fleet/agent-02-x/c", "2026-01-01T00:00:00Z")
	notes := f.syncBack(ctx, "agent-02", "T1")
	if got := linkGit(t, canon, "rev-parse", "fleet/agent-02-2/b"); got != b {
		t.Errorf("canonical fleet/agent-02-2/b = %q, want %s", got, b)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "fleet/agent-02-x/c on pc2 was ignored: Push your work on branches named fleet/agent-02/") {
		t.Errorf("notes = %q", notes)
	}
	want := map[string]string{"T1": "", "T2": "fleet/agent-02-2/b"}
	check := func() {
		t.Helper()
		for task, br := range want {
			if tk, err := f.db.Task(task); err != nil || tk.Branch != br {
				t.Errorf("%s branch = %q, %v; want %q", task, tk.Branch, err, br)
			}
		}
	}
	check()

	// Named for the container: the one slot with no branch on record gets it, and keeps it.
	branch("fleet/agent-02/d", "2026-01-03T00:00:00Z")
	f.syncBack(ctx, "agent-02:2", "T2")
	want["T1"] = "fleet/agent-02/d"
	check()
	branch("fleet/agent-02/e", "2026-01-04T00:00:00Z")
	branch("fleet/agent-02-2/f", "2026-01-04T00:00:00Z")
	f.syncBack(ctx, "agent-02", "T1")
	check()
}

// Named for the container with two slots open and branchless: the syncing worker's task takes it.
func TestSyncBackContainerBranchAmbiguous(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, work := lp.f, lp.work
	a := f.cfg.Agents["agent-02"]
	a.Slots = 2
	f.cfg.Agents["agent-02"] = a
	for task, w := range map[string]string{"T1": "agent-02", "T2": "agent-02:2"} {
		_ = f.db.OpenTask(task, w, "karmax", t0)
		_ = f.db.SetTaskRepo(task, "proj")
	}
	if _, err := f.syncOut(context.Background(), "agent-02", "proj"); err != nil {
		t.Fatal(err)
	}
	linkGit(t, work, "switch", "-q", "-c", "fleet/agent-02/x", "main")
	linkCommit(t, work, "x")
	f.syncBack(context.Background(), "agent-02:2", "T2")
	for task, want := range map[string]string{"T1": "", "T2": "fleet/agent-02/x"} {
		if tk, _ := f.db.Task(task); tk.Branch != want {
			t.Errorf("%s branch = %q, want %q", task, tk.Branch, want)
		}
	}
}
