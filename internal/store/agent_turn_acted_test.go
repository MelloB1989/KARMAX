package store

import (
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

// A turn that began a tool before the daemon stopped is closed by the next
// start, never run again; one that began nothing is run again once.
func TestATurnThatBeganToActIsNeverRunAgain(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now().Add(-time.Minute)
	for _, id := range []string{"acted", "idle"} {
		if _, err := s.StartAgentTurn(AgentTurn{ID: "t-" + id, AgentID: "a", EventID: id, Attempt: 1, StartedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.MarkTurnActed("acted", "billing_send_invoice"); err != nil {
		t.Fatal(err)
	}
	turns, err := s.ReapStaleTurns(time.Now(), 2)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]AgentTurn{}
	for _, x := range turns {
		got[x.EventID] = x
	}
	if x := got["acted"]; x.Status != TurnDead || x.Acted != "billing_send_invoice" {
		t.Errorf("the turn that began an invoice is %q (began %q); a restart runs it again", x.Status, x.Acted)
	}
	if x := got["idle"]; x.Status != TurnInterrupted {
		t.Errorf("the turn that did nothing is %q, want it run again", x.Status)
	}
	// Delivered again, the begun one stays closed; the idle one runs, once.
	if owned, _ := s.StartAgentTurn(AgentTurn{ID: "t2", AgentID: "a", EventID: "acted", Attempt: 1}); owned {
		t.Error("a redelivery runs the turn that began an invoice again")
	}
	if owned, _ := s.StartAgentTurn(AgentTurn{ID: "t3", AgentID: "a", EventID: "idle", Attempt: 1, StartedAt: at}); !owned {
		t.Fatal("the turn that did nothing is not run again")
	}
	turns, err = s.ReapStaleTurns(time.Now(), 2)
	if err != nil || len(turns) != 1 || turns[0].Status != TurnDead {
		t.Errorf("after its second try the idle turn is %+v (%v), want dead", turns, err)
	}
}
