package ledger

import (
	"testing"
	"time"
)

// Somebody writes the same words twice to a session that is busy. The first is in, and comes into the transcript only
// when Claude Code gets to it; the second stands in the input box by then. What the transcript has is the first: were
// it the second, that one would be over as sent, and it is not in.
func TestReviewSameWordsTwice(t *testing.T) {
	db := open(t)
	at := time.Now().Add(-time.Minute)
	for n, id := range []string{"w-first", "w-second"} {
		if _, err := db.Enqueue(Queued{ID: id, Session: "chat-mate", Of: "1", Login: "w1@example.com", Text: "go on", Stays: true, At: at}, 5, 20); err != nil {
			t.Fatal(err)
		}
		if is, err := db.QueueGo(id, "sum", at.Add(time.Duration(n)*10*time.Second)); !is || err != nil {
			t.Fatal(is, err)
		}
		if n == 0 {
			if is, err := db.QueueMove(id, QueueSent, "", at, QueueGoing); !is || err != nil {
				t.Fatal(is, err)
			}
		}
	}
	if id, err := db.QueueClaim("chat-mate", "m-1", "sum", at.Add(40*time.Second)); err != nil || id != "w-first" {
		second, _ := db.QueuedByID("w-second")
		t.Errorf("%q %v; the second, which is not in, is marked with %q", id, err, second.Msg)
	}
}
