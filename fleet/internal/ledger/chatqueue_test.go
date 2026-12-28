package ledger

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// One order for all of a session, and an id once, though many ask at the same moment.
func TestQueueOrder(t *testing.T) {
	t.Parallel()
	db, err := Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	add := func(id, login, client, asked string) (Queued, error) {
		return db.Enqueue(Queued{ID: id, Session: "chat-a", Of: "1", Login: login, Client: client, Asked: asked, Text: asked, Stays: true, At: now}, 5, 20)
	}
	var wg sync.WaitGroup
	for _, id := range []string{"w-1", "w-2", "w-3", "w-4"} {
		wg.Go(func() {
			if _, err := add(id, "Ada@example.com", "client-one", "hello"); err != nil {
				t.Error(err)
			}
			if _, err := add(id+"b", "bob@example.com", "client-"+id, "hello"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	all, err := db.QueueOpen("chat-a")
	if err != nil || len(all) != 5 {
		t.Fatalf("%v %+v", err, all)
	}
	for i, q := range all {
		if q.Ord != int64(i+1) {
			t.Errorf("%d: %+v", i, q)
		}
	}
	first := all[0]
	if _, err := add("w-9", first.Login, first.Client, "other"); !errors.Is(err, ErrQueueOther) {
		t.Errorf("other words: %v", err)
	}

	// One taken back is put in again at the end; one that may be there is not.
	if is, err := db.QueueMove(first.ID, QueueBack, "", now, QueueWaiting); !is || err != nil {
		t.Fatal(is, err)
	}
	if q, err := add("w-9", first.Login, first.Client, "hello"); err != nil || q.ID != first.ID || q.State != QueueWaiting || q.Ord != 6 {
		t.Errorf("%+v %v", q, err)
	}
	if is, err := db.QueueGo(first.ID, "sum", now); !is || err != nil {
		t.Fatal(is, err)
	}
	if is, _ := db.QueueMove(first.ID, QueueBack, "", now, QueueWaiting); is {
		t.Error("one that is going was taken back")
	}
	if is, err := db.QueueMove(first.ID, QueueUnsure, "", now, QueueGoing); !is || err != nil {
		t.Fatal(is, err)
	}
	if q, err := add("w-9", first.Login, first.Client, "hello"); err != nil || q.State != QueueUnsure {
		t.Errorf("%+v %v", q, err)
	}

	// The transcript has it after all: found once, under one message.
	for range 2 {
		if id, err := db.QueueClaim("chat-a", "u1-0", "sum", now.Add(time.Second)); id != first.ID || err != nil {
			t.Errorf("%q %v", id, err)
		}
	}
	if id, err := db.QueueClaim("chat-a", "u2-0", "sum", now.Add(time.Second)); id != "" || err != nil {
		t.Errorf("%q %v", id, err)
	}
	if q, _ := db.QueuedByID(first.ID); q.State != QueueSent || q.Text != "" {
		t.Errorf("%+v", q)
	}
	if err := db.DropQueued(now.Add(time.Hour), 1); err != nil {
		t.Fatal(err)
	}
	if all, _ := db.QueueOpen("chat-a"); len(all) != 4 { // what waits is never dropped
		t.Errorf("%+v", all)
	}
}
