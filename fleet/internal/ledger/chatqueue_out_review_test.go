package ledger

import (
	"testing"
	"time"
)

// A client that knows of no queue hung up while its message stood in the input box, so its writer is to hear how it
// ends. An admin takes it out soon after: it did not go in, and its writer must hear that.
func TestReviewTakenOutAfterItsClientHungUp(t *testing.T) {
	db := open(t)
	at := time.Now()
	if _, err := db.Enqueue(Queued{ID: "w-old", Session: "chat-mate", Of: "1", Login: "w1@example.com", Text: "go on", At: at}, 5, 20); err != nil {
		t.Fatal(err)
	}
	if is, err := db.QueueGo("w-old", "sum", at); !is || err != nil {
		t.Fatal(is, err)
	}
	if is, err := db.QueueHung("w-old"); !is || err != nil {
		t.Fatal(is, err)
	}
	if is, err := db.QueueOut("w-old", QueueRefused, "out", at.Add(40*time.Second)); !is || err != nil {
		t.Fatal(is, err)
	}
	if l, err := db.QueueUntold(time.Minute); err != nil || len(l) != 1 {
		t.Errorf("its writer is not told: %+v %v", l, err)
	}
}
