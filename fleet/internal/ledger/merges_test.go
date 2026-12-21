package ledger

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestAMergeKeepsItsGatesAndCommits(t *testing.T) {
	db := open(t)
	id, err := db.AddMerge(Merge{Project: "shop", Item: "cart", Task: "t1", Repo: "shop", Branch: "fleet/a/cart", Base: "main",
		Risky: []string{"migrations/001.sql"}, Head: "abc", Checked: "abc", At: t0})
	if err != nil {
		t.Fatal(err)
	}
	m, err := db.GetMerge(id)
	if err != nil || m.State != MergeWaiting || m.Review != GatePending || m.CI != GatePending || m.Head != "abc" || m.Checked != "abc" ||
		len(m.Risky) != 1 || m.Item != "cart" {
		t.Fatalf("queued: %+v %v", m, err)
	}
	if err := db.UpdateMerge(id, MergeUpdate{Review: ptrTo(GatePassed), Task: ptrTo("t2"), Head: ptrTo("def")}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if m, _ = db.GetMerge(id); m.Review != GatePassed || m.Task != "t2" || m.Head != "def" || m.Checked != "abc" || !m.Updated.Equal(t0.Add(time.Minute)) {
		t.Fatalf("updated: %+v", m)
	}
	if err := db.UpdateMerge(99, MergeUpdate{State: ptrTo(MergeReady)}, t0); err != ErrNoMerge {
		t.Fatalf("an unknown merge: %v", err)
	}
}

func TestOnlyOneOfTwoRacingMovesOfAMergeWins(t *testing.T) {
	db := open(t)
	id, _ := db.AddMerge(Merge{Project: "shop", Task: "t1", Repo: "shop", Branch: "b", Base: "main", State: MergeReady, At: t0})
	won, err := db.UpdateMergeIf(id, MergeReady, MergeUpdate{State: ptrTo(MergeRunning)}, t0)
	if err != nil || !won {
		t.Fatalf("first: %v %v", won, err)
	}
	won, err = db.UpdateMergeIf(id, MergeReady, MergeUpdate{State: ptrTo(MergeRunning)}, t0)
	if err != nil || won {
		t.Fatalf("second: %v %v", won, err)
	}
	if _, err := db.UpdateMergeIf(99, MergeReady, MergeUpdate{}, t0); err != ErrNoMerge {
		t.Fatalf("an unknown merge: %v", err)
	}
	if open, _ := db.Merges("shop", true); len(open) != 1 || open[0].State != MergeRunning {
		t.Fatalf("open: %+v", open)
	}
}

func TestAnApprovalKeepsItsAskAndTokenHash(t *testing.T) {
	db := open(t)
	id, err := db.AddApproval(Approval{Agent: "lead-shop", Tool: "merge", Reason: "risky", Kind: ApprovalMerge, Project: "shop", Ref: "1",
		At: t0, Expires: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if h, err := db.ApprovalAskToken(id); err != nil || h != "" {
		t.Fatalf("before: %q %v", h, err)
	}
	if err := db.SetApprovalAsk(id, "ask-1", "hash"); err != nil {
		t.Fatal(err)
	}
	a, err := db.GetApproval(id)
	if err != nil || a.AskID != "ask-1" || a.Kind != ApprovalMerge || a.Ref != "1" {
		t.Fatalf("approval: %+v %v", a, err)
	}
	if h, _ := db.ApprovalAskToken(id); h != "hash" {
		t.Fatalf("hash: %q", h)
	}
}

func ptrTo[T any](v T) *T { return &v }

// A ledger made by a fleetd before the merge pipeline's columns gets them added, and keeps its merges.
func TestAnOlderLedgersMergesGetHeadCheckedAndNonce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// feat/fleet-projects' merges and approvals tables, as they were.
	if _, err := old.Exec(`CREATE TABLE merges (
  id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, item TEXT, task TEXT NOT NULL,
  repo TEXT NOT NULL, branch TEXT NOT NULL, base TEXT NOT NULL, state TEXT NOT NULL,
  review TEXT NOT NULL, review_task TEXT, review_note TEXT, ci TEXT NOT NULL, ci_job TEXT,
  risky TEXT, approval INTEGER, requested_by TEXT, at INTEGER NOT NULL, updated INTEGER NOT NULL,
  merged INTEGER, merge_commit TEXT, error TEXT);
CREATE TABLE approvals (
  id INTEGER PRIMARY KEY AUTOINCREMENT, agent TEXT NOT NULL, task TEXT, tool TEXT NOT NULL,
  args TEXT, reason TEXT, state TEXT NOT NULL, decided_by TEXT, note TEXT,
  at INTEGER NOT NULL, decided INTEGER, expires INTEGER NOT NULL, kind TEXT, project TEXT, ref TEXT);
INSERT INTO merges(project, task, repo, branch, base, state, review, ci, at, updated)
  VALUES('shop', 't1', 'shop', 'fleet/a/cart', 'main', 'waiting', 'pending', 'pending', 1, 1);`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if m, err := db.GetMerge(1); err != nil || m.Head != "" || m.Branch != "fleet/a/cart" {
		t.Fatalf("the older merge: %+v %v", m, err)
	}
	if err := db.UpdateMerge(1, MergeUpdate{Head: ptrTo("abc"), Checked: ptrTo("abc"), Nonce: ptrTo("n1")}, t0); err != nil {
		t.Fatal(err)
	}
	if m, err := db.GetMerge(1); err != nil || m.Head != "abc" || m.Checked != "abc" || m.Nonce != "n1" {
		t.Fatalf("after the migration: %+v %v", m, err)
	}
	id, err := db.AddApproval(Approval{Agent: "lead-shop", Tool: "merge", Kind: ApprovalMerge, Head: "abc", At: t0, Expires: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := db.GetApproval(id); err != nil || a.Head != "abc" {
		t.Fatalf("approval: %+v %v", a, err)
	}
}

// A decision moves only a pending request whose time has not run out, checked in the same statement.
func TestADecisionNeverMovesAnExpiredRequest(t *testing.T) {
	db := open(t)
	id, err := db.AddApproval(Approval{Agent: "lead-shop", Tool: "merge", Kind: ApprovalMerge, At: t0, Expires: t0.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.DecideApproval(id, Approved, "operator", "", t0.Add(time.Minute)); err != nil || ok {
		t.Fatalf("an expired request was approved: %v %v", ok, err)
	}
	if ok, err := db.DecideApproval(id, Approved, "operator", "", t0.Add(time.Second)); err != nil || !ok {
		t.Fatalf("a live request: %v %v", ok, err)
	}
}
