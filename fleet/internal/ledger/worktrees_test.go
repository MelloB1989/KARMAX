package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

func TestATaskWorktreeIsRecordedOnceThenPendingThenRemoved(t *testing.T) {
	t.Parallel()
	db := open(t)
	for _, w := range []TaskWorktree{
		{Task: "t1", Agent: "agent-03", Path: "/work/wt/r.agent-03-a", Branch: "fleet/agent-03/a", Created: t0, Recorded: t0},
		{Task: "t1", Agent: "agent-03", Path: "/work/wt/r.agent-03-b", Recorded: t0},
		{Task: "t2", Agent: "agent-03:2", Path: "/work/wt/r.agent-03-c", Recorded: t0},
	} {
		if ok, err := db.AddTaskWorktree(w); err != nil || !ok {
			t.Fatalf("add %s: %v %v", w.Path, ok, err)
		}
	}
	if ok, err := db.AddTaskWorktree(TaskWorktree{Task: "t1", Agent: "agent-03", Path: "/work/wt/r.agent-03-a", Recorded: t0}); err != nil || ok {
		t.Fatalf("again: %v %v", ok, err)
	}
	ws, err := db.TaskWorktrees("t1")
	if err != nil || len(ws) != 2 || ws[0].N != 1 || ws[1].N != 2 || ws[0].Branch != "fleet/agent-03/a" || !ws[0].Created.Equal(t0) {
		t.Fatalf("t1: %+v %v", ws, err)
	}
	if err := db.WorktreePending("t1", ws[0].Path, "push: no route", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.WorktreePending("t1", ws[0].Path, "push: no route", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if first, err := db.WorktreeTold("t1", ws[0].Path); err != nil || !first {
		t.Fatalf("told: %v %v", first, err)
	}
	if first, err := db.WorktreeTold("t1", ws[0].Path); err != nil || first {
		t.Fatalf("told again: %v %v", first, err)
	}
	p, err := db.PendingWorktrees("agent-03")
	if err != nil || len(p) != 2 || p[0].State != WorktreeRescuePending || !p[0].PendingSince.Equal(t0.Add(time.Minute)) {
		t.Fatalf("pending: %+v %v", p, err)
	}
	if err := db.WorktreeRemoved("t1", ws[0].Path, "refs/fleet/rescue/t1/1", "rescued", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	p, err = db.PendingWorktrees("")
	if err != nil || len(p) != 2 || p[0].Path != "/work/wt/r.agent-03-b" {
		t.Fatalf("after removal: %+v %v", p, err)
	}
	if err := db.WorktreeLeave("t2", "/work/wt/r.agent-03-c", "in use"); err != nil {
		t.Fatal(err)
	}
	if p, _ := db.PendingWorktrees(""); len(p) != 1 {
		t.Fatalf("after one is left: %+v", p)
	}
	if w, err := db.WorktreeAt("/work/wt/r.agent-03-c"); err != nil || w == nil || w.State != WorktreeLeft {
		t.Fatalf("at: %+v %v", w, err)
	}
	ws, _ = db.TaskWorktrees("t1")
	if ws[0].RescuedRef != "refs/fleet/rescue/t1/1" || ws[0].State != "" || ws[0].Removed.IsZero() {
		t.Fatalf("removed row: %+v", ws[0])
	}
}

func hasTable(t *testing.T, db *DB, name string) bool {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// A fresh ledger has task_worktrees, and so does one made before it was.
func TestTaskWorktreesExistsOnAFreshAndAnExistingLedger(t *testing.T) {
	t.Parallel()
	if db := open(t); !hasTable(t, db, "task_worktrees") {
		t.Fatal("a fresh ledger has no task_worktrees")
	}
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`DROP TABLE task_worktrees`); err != nil { // as a ledger from before it
		t.Fatal(err)
	}
	if err := db.OpenTask("t1", "agent-01", "operator", t0); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !hasTable(t, db, "task_worktrees") {
		t.Fatal("an existing ledger has no task_worktrees once opened")
	}
	if tk, err := db.Task("t1"); err != nil || tk.Agent != "agent-01" {
		t.Fatalf("its task: %+v %v", tk, err)
	}
	if ok, err := db.AddTaskWorktree(TaskWorktree{Task: "t1", Agent: "agent-01", Path: "/work/wt/x", Recorded: t0}); err != nil || !ok {
		t.Fatalf("add: %v %v", ok, err)
	}
}

// A removed row is no worktree's: WorktreeAt finds the one still there, or
// none. A row for review is not tried again.
func TestWorktreeAtIgnoresRemovedRowsAndReviewIsNotPending(t *testing.T) {
	t.Parallel()
	db := open(t)
	p := "/work/wt/r.agent-03-a"
	_, _ = db.AddTaskWorktree(TaskWorktree{Task: "t1", Agent: "agent-03", Path: p, Recorded: t0})
	_, _ = db.AddTaskWorktree(TaskWorktree{Task: "t2", Agent: "agent-03", Path: p, Recorded: t0.Add(time.Hour)})
	if err := db.WorktreeRemoved("t2", p, "", "clean", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if w, err := db.WorktreeAt(p); err != nil || w == nil || w.Task != "t1" {
		t.Fatalf("at: %+v %v", w, err)
	}
	if err := db.WorktreeReview("t1", p, "refs/fleet/rescue/t1/1-abc1234", "kept for review: .env", ""); err != nil {
		t.Fatal(err)
	}
	if ws, err := db.PendingWorktrees(""); err != nil || len(ws) != 0 {
		t.Fatalf("pending: %+v %v", ws, err)
	}
	if ws, _ := db.TaskWorktrees("t1"); ws[0].State != WorktreePendingReview || ws[0].RescuedRef != "refs/fleet/rescue/t1/1-abc1234" {
		t.Fatalf("row: %+v", ws[0])
	}
	_ = db.WorktreeRemoved("t1", p, "", "gone", t0.Add(3*time.Hour))
	if w, err := db.WorktreeAt(p); err != nil || w != nil {
		t.Fatalf("at, all removed: %+v %v", w, err)
	}
}

// A parked task's row is open: known, never to remove, until the task ends
// for good; then it is the task's to remove like any other.
func TestAnOpenRowIsNotRemovedUntilItsTaskEnds(t *testing.T) {
	t.Parallel()
	db := open(t)
	now := time.Now().Truncate(time.Second)
	p := "/work/wt/repo.agent-01-x"
	if _, err := db.AddTaskWorktree(TaskWorktree{Task: "t1", Agent: "agent-01", Path: p, Recorded: now, State: WorktreeOpen}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := db.PendingWorktrees(""); len(rows) != 0 {
		t.Fatalf("pending: %+v", rows)
	}
	if rows, _ := db.HeldWorktrees(); len(rows) != 1 {
		t.Fatalf("held: %+v", rows)
	}
	if _, err := db.AddTaskWorktree(TaskWorktree{Task: "t1", Agent: "agent-01", Path: p, Recorded: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := db.PendingWorktrees(""); len(rows) != 1 || rows[0].State != "" {
		t.Fatalf("after its task ended: %+v", rows)
	}
	if err := db.WorktreeReleased("t1", p, "released", now); err != nil {
		t.Fatal(err)
	}
	if r, _ := db.WorktreeAt(p); r != nil {
		t.Fatalf("released, still open: %+v", r)
	}
}
