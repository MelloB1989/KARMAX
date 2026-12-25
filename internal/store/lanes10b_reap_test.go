package store

import (
	"testing"
	"time"
)

// A restart redelivers what was open in the order it came: a chat's messages
// resumed newest first were answered back to front.
func TestInterruptedTurnsComeBackOldestFirst(t *testing.T) {
	s := turnStore(t)
	base := time.Now().Add(-time.Minute)
	for i, ev := range []string{"m1", "m2", "m3"} {
		tr := turn("t-"+ev, ev)
		tr.StartedAt = base.Add(time.Duration(i) * time.Millisecond)
		if _, err := s.StartAgentTurn(tr); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ReapStaleTurns(time.Now(), 3)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, tr := range got {
		order = append(order, tr.EventID)
	}
	if len(order) != 3 || order[0] != "m1" || order[1] != "m2" || order[2] != "m3" {
		t.Fatalf("reaped in the order %v, not as they came", order)
	}
}
