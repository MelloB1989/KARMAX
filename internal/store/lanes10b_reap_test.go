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

// A process killed after it marked the turns it found and before it handed them
// on leaves them to the next one. One marked long ago is history.
func TestTurnsMarkedByAStartThatDiedAreTakenUpByTheNext(t *testing.T) {
	s := newTestStore(t)
	for _, id := range []string{"a", "b", "old"} {
		if _, err := s.StartAgentTurn(AgentTurn{ID: "t-" + id, AgentID: "x", EventID: id, EventKind: "comms.message", EventJSON: "{}", Attempt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	reap := func() (ids string) {
		t.Helper()
		turns, err := s.ReapStaleTurns(time.Now().Add(time.Second), 3)
		if err != nil {
			t.Fatal(err)
		}
		for _, turn := range turns {
			if turn.Status != TurnInterrupted || turn.Attempt != 1 {
				t.Errorf("%s is %s after %d attempts", turn.EventID, turn.Status, turn.Attempt)
			}
			ids += turn.EventID + " "
		}
		return ids
	}
	if got := reap(); got != "a b old " {
		t.Fatalf("the first start found %q", got)
	}
	if _, err := s.DB().Exec(`UPDATE agent_turns SET finished_at = ? WHERE event_id = 'old'`, time.Now().Add(-25*time.Hour).UTC()); err != nil {
		t.Fatal(err)
	}
	// It died before it handed b on.
	if err := s.FinishAgentTurn("a", TurnOK, ""); err != nil {
		t.Fatal(err)
	}
	if got := reap(); got != "b " {
		t.Errorf("the next start found %q", got)
	}
	// Nobody takes b: the day counts from the first mark, however many starts
	// there are in it.
	if _, err := s.DB().Exec(`UPDATE agent_turns SET finished_at = ? WHERE event_id = 'b'`, time.Now().Add(-23*time.Hour).UTC()); err != nil {
		t.Fatal(err)
	}
	if got := reap(); got != "b " {
		t.Errorf("within the day a start found %q", got)
	}
	var marked time.Time
	if err := s.DB().QueryRow(`SELECT finished_at FROM agent_turns WHERE event_id = 'b'`).Scan(&marked); err != nil || time.Since(marked) < 22*time.Hour {
		t.Errorf("marked again at %v (%v)", marked, err)
	}
}
