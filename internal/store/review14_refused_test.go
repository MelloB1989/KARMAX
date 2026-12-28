package store

import (
	"testing"
	"time"
)

// Closing a turn its agent refused closes the row, so its note goes too.
func TestReview14ARefusedTurnHasNoNote(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	if ok, err := s.NoteOpenTurn("e1", "n", time.Hour); err != nil || !ok {
		t.Fatalf("noting: %v %v", ok, err)
	}
	if err := s.RefuseAgentTurn("e1", "too far behind"); err != nil {
		t.Fatal(err)
	}
	row, _, err := s.AgentTurnByEvent("e1")
	if err != nil || row.Status != TurnFailed {
		t.Fatalf("its row is %s: %v", row.Status, err)
	}
	if _, found, _ := s.TurnNote("e1"); found {
		t.Error("the row is closed and its note is still there")
	}
}
