package store

import (
	"go.uber.org/zap"
	"path/filepath"
	"testing"
	"time"
)

func TestParkedTurnsAreDueAndResumable(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now().Add(-time.Minute)
	if _, err := s.StartAgentTurn(AgentTurn{ID: "t1", AgentID: "a", EventID: "e1", EventKind: "comms.message", EventJSON: "{}", Attempt: 1, StartedAt: start}); err != nil {
		t.Fatal(err)
	}
	retry := time.Now().Add(10 * time.Minute)
	if err := s.ParkAgentTurn("e1", retry, "Claude Code unavailable"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountWaitingTurns(); n != 1 {
		t.Fatalf("waiting = %d", n)
	}
	if due, _ := s.DueWaitingTurns(time.Now(), 10); len(due) != 0 {
		t.Fatalf("not due yet, got %d", len(due))
	}
	due, err := s.DueWaitingTurns(retry.Add(time.Second), 10)
	if err != nil || len(due) != 1 || due[0].EventID != "e1" {
		t.Fatalf("due: %v %+v", err, due)
	}
	// A parked turn is redelivered by opening it again.
	owned, err := s.StartAgentTurn(AgentTurn{ID: "t2", AgentID: "a", EventID: "e1", EventKind: "comms.message", EventJSON: "{}", Attempt: 1})
	if err != nil || !owned {
		t.Fatalf("a waiting turn must be resumable: owned=%v err=%v", owned, err)
	}
	if n, _ := s.CountWaitingTurns(); n != 0 {
		t.Fatalf("waiting after resume = %d", n)
	}
}
