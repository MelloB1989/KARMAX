package ledger

import (
	"testing"
	"time"
)

// A reply joins its parent's thread and keeps the sender's task apart from the assigner's thread.
func TestAReplyJoinsItsParentsThread(t *testing.T) {
	t.Parallel()
	db := open(t)
	root, err := db.BeginRelay(Relay{From: "agent-01", To: "agent-02", Text: "is Reserve() in?", Kind: KindQuestion, At: t0,
		Project: "shop", FromTask: "t-checkout", ToTask: "t-cart"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.StartThread(root); err != nil {
		t.Fatal(err)
	}
	thread, project, err := db.ThreadOf(root)
	if err != nil || thread != root || project != "shop" {
		t.Fatalf("thread of root: %d %q %v", thread, project, err)
	}
	reply, _ := db.BeginRelay(Relay{From: "agent-02", To: "agent-01", Text: "yes", Kind: KindAnswer, At: t0.Add(time.Minute),
		Project: "shop", FromTask: "t-cart", ToTask: "t-checkout", ReplyTo: root, Thread: thread})
	_ = db.EndRelay(root, nil)
	_ = db.EndRelay(reply, nil)
	got, err := db.PeerMessages(ThreadQuery{Thread: root})
	if err != nil || len(got) != 2 {
		t.Fatalf("thread: %+v %v", got, err)
	}
	if got[1].ReplyTo != root || got[1].Thread != root || got[1].FromTask != "t-cart" || got[1].ToTask != "t-checkout" || got[1].Kind != KindAnswer {
		t.Fatalf("reply: %+v", got[1])
	}
	if byTask, _ := db.PeerMessages(ThreadQuery{Task: "t-checkout"}); len(byTask) != 2 {
		t.Fatalf("by task: %+v", byTask)
	}
	if owes, _ := db.TaskThread("t-checkout"); len(owes) != 0 {
		t.Fatalf("a peer message landed in the assigner's thread: %+v", owes)
	}
	if n, _ := db.PeerCounts("shop"); n["t-cart"] != 2 || n["t-checkout"] != 2 {
		t.Fatalf("counts: %v", n)
	}
}

// A message held for a plan task goes to the agent that takes it, and is read when that agent's next turn starts.
func TestAHeldMessageFindsItsAgentAndIsReadOnItsNextTurn(t *testing.T) {
	t.Parallel()
	db := open(t)
	id, err := db.addRelay(Relay{From: "agent-01", To: PlanTaskAddr("shop", "cart"), Text: "need Reserve()", Kind: KindBlocker,
		At: t0, Error: HeldForTask, Project: "shop", Thread: 0})
	if err != nil {
		t.Fatal(err)
	}
	_ = db.StartThread(id)
	if p, _ := db.Pending("agent-02", time.Time{}); len(p) != 0 {
		t.Fatalf("held for the task, yet pending for an agent: %+v", p)
	}
	if n, err := db.AddressHeld("shop", "cart", "agent-02", "t-cart"); err != nil || n != 1 {
		t.Fatalf("address: %d %v", n, err)
	}
	if p, _ := db.Pending("agent-02", time.Time{}); len(p) != 1 {
		t.Fatalf("pending after address: %+v", p)
	}
	_ = db.EndRelay(id, nil)
	_ = db.StampDelivered(id, t0.Add(time.Minute))
	_ = db.AddEvent(Event{Agent: "agent-02", At: t0.Add(30 * time.Second), Kind: "UserPromptSubmit"})
	if n, _ := db.ReadByTurns(); n != 0 {
		t.Fatalf("a turn before delivery read it")
	}
	_ = db.AddEvent(Event{Agent: "agent-02", At: t0.Add(2 * time.Minute), Kind: "UserPromptSubmit"})
	if n, _ := db.ReadByTurns(); n != 1 {
		t.Fatalf("read: %d", n)
	}
	got, _ := db.PeerMessages(ThreadQuery{Project: "shop"})
	if len(got) != 1 || !got[0].ReadAt.Equal(t0.Add(2*time.Minute)) || got[0].ToTask != "t-cart" || got[0].To != "agent-02" {
		t.Fatalf("%+v", got)
	}
}
