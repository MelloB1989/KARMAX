package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A message that was read stays sent when its session was cleared after it: a
// /clear begins another transcript, and a fleetd started anew knows of no look before.
func TestReviewReadBeforeAClearStaysSent(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.stop() // its own looks would be in between
	db, err := ledger.Open(c.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c.q.DB = db
	went := time.Now().Add(-time.Hour)
	c.f.mu.Lock()
	c.f.sessions[4].Status = fleetapi.StatusIdle
	s := c.f.sessions[4]
	c.f.transcript[s.Claude] = fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"yes"}}`+"\n", went.Add(time.Second).UTC().Format(time.RFC3339Nano))
	c.f.mu.Unlock()
	x, err := db.Enqueue(ledger.Queued{ID: "w-1", Session: s.Name, Of: deskAt(s).Of, Login: "w1@example.com", Stays: true, Text: "yes", At: went}, 50, 50)
	if err != nil {
		t.Fatal(err)
	}
	if is, err := db.QueueGo(x.ID, queueSum("yes"), went); !is || err != nil {
		t.Fatal(is, err)
	}
	if is, err := db.QueueMove(x.ID, ledger.QueueSent, "", went, ledger.QueueGoing); !is || err != nil {
		t.Fatal(is, err)
	}
	look := func(when string) {
		had, gone := map[string]bool{}, map[string]time.Time{} // as after a start of fleetd
		for range 2 {
			if err := c.q.lose(t.Context(), had, gone); err != nil {
				t.Fatal(err)
			}
			for id := range gone {
				gone[id] = time.Now().Add(-queueProof)
			}
		}
		if x, err := db.QueuedByID(x.ID); err != nil || x.State != ledger.QueueSent {
			t.Errorf("%s: %s %v", when, x.State, err)
		}
	}
	look("before the /clear")
	c.f.mu.Lock()
	c.f.sessions[4].Claude = "claude-cleared"
	c.f.transcript["claude-cleared"] = ""
	c.f.mu.Unlock()
	look("after the /clear")
}
