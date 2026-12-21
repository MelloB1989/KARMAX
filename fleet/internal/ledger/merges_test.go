package ledger

import (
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
