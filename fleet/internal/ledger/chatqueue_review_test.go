package ledger

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func reviewQueue(t *testing.T) (*DB, func(id, client string, stays bool) Queued) {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, func(id, client string, stays bool) Queued {
		t.Helper()
		q, err := db.Enqueue(Queued{ID: id, Session: "chat-a", Of: "1", Login: "ada@example.com", Client: client, Asked: "hello", Text: "hello", Stays: stays, At: time.Now()}, 5, 20)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
}

// Many read a new message at the same moment, as all streams do: it has one id for all of them.
func TestReviewClaimAtOnce(t *testing.T) {
	t.Parallel()
	db, add := reviewQueue(t)
	for n := range 50 {
		id, sum, now := fmt.Sprintf("w-%d", n), fmt.Sprintf("sum-%d", n), time.Now()
		add(id, "", true)
		if is, err := db.QueueGo(id, sum, now); !is || err != nil {
			t.Fatal(is, err)
		}
		if is, err := db.QueueMove(id, QueueSent, "", now, QueueGoing); !is || err != nil {
			t.Fatal(is, err)
		}
		got := make([]string, 8)
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() { got[i], _ = db.QueueClaim("chat-a", "u-"+id, sum, now) })
		}
		wg.Wait()
		for _, one := range got {
			if one != id {
				t.Fatalf("message %d: %q, want %s for all", n, got, id)
			}
		}
	}
}

// One that was unsure did not arrive, and its writer writes it anew, as the docs say: the transcript's message is the new one.
func TestReviewWrittenAnew(t *testing.T) {
	t.Parallel()
	db, add := reviewQueue(t)
	now := time.Now()
	for i, end := range []string{QueueUnsure, QueueSent} {
		id, at := fmt.Sprintf("w-%d", i), now.Add(time.Duration(i)*time.Minute)
		add(id, "client-"+id, true)
		if is, err := db.QueueGo(id, "sum", at); !is || err != nil {
			t.Fatal(is, err)
		}
		if is, err := db.QueueMove(id, end, "", at, QueueGoing); !is || err != nil {
			t.Fatal(is, err)
		}
	}
	if id, err := db.QueueClaim("chat-a", "u1-0", "sum", now.Add(time.Minute)); id != "w-1" || err != nil {
		t.Errorf("the transcript's message is %q %v, want w-1", id, err)
	}
	if q, _ := db.QueuedByID("w-0"); q.State != QueueUnsure {
		t.Errorf("the one that never arrived is %s", q.State)
	}
}

// The same id asked first without and then with "queue": who was told "queued" is not taken out at a restart.
func TestReviewStaysWhenAskedAgain(t *testing.T) {
	t.Parallel()
	db, add := reviewQueue(t)
	add("w-1", "client-one", false)
	add("w-2", "client-one", true)
	if n, err := db.QueueLeft(time.Now()); n != 0 || err != nil {
		t.Errorf("%d taken out %v, and its writer was told that it waits", n, err)
	}
}
