package daemon

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A word about T1 waits for the agent's send lock; T1 is done and T2, another person's, begins.
func TestReviewASteerLandsInTheNextTask(t *testing.T) {
	f, boxes, _ := newFleet(t)
	ctx := context.Background()
	if err := f.Assign(ctx, "agent-03", "T1", "operator", "", t0); err != nil {
		t.Fatal(err)
	}
	mu := f.sendLock("agent-03")
	mu.Lock()
	done := make(chan error, 1)
	go func() { done <- f.Followup(ctx, "T1", "ada@example.com", "for the first", t0) }()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if id, _ := f.db.LastInstruction("T1"); id > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("it is not on the ledger")
		}
	}
	if err := f.Close("agent-03", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.Assign(ctx, "agent-03", "T2", "bob@example.org", "", t0); err != nil {
		t.Fatal(err)
	}
	mu.Unlock()
	err := <-done
	for _, c := range boxes["agent-03"].calls {
		if strings.Contains(c, "for the first") {
			t.Errorf("T2's session is told %q (%v)", c, err)
		}
	}
}
