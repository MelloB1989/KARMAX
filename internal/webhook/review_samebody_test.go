package webhook

import (
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// What happened is told by a header with many senders, and some give an id in
// a header that is not on the list: neither is a resend.
func TestReviewSameBodyAnotherHeaderIsAnotherEvent(t *testing.T) {
	for _, h := range []string{"X-Gitlab-Event", "X-Event-Key", "X-Gitlab-Event-UUID", "X-Request-UUID"} {
		t.Run(h, func(t *testing.T) {
			r := newSameBodyRig(t)
			r.send("POST", "/once", `{"id":7}`, h, "one")
			r.now = r.now.Add(time.Second)
			r.send("POST", "/once", `{"id":7}`, h, "two")
			r.want(2)
		})
	}
}

// On, off and on again: the third is a change, but nothing in it says so, and
// it is dropped as a resend of the first. This is the known price of the option,
// documented next to it in karmax.yaml.example.
func TestReviewSameBodyBackToTheStateBefore(t *testing.T) {
	r := newSameBodyRig(t)
	for _, body := range []string{`{"door":"open"}`, `{"door":"shut"}`, `{"door":"open"}`} {
		r.send("POST", "/once", body)
		r.now = r.now.Add(5 * time.Second)
	}
	r.want(2)
}

// Two processes over one database, as while an update hands over.
func TestReviewSameBodyTwoProcessesOneEvent(t *testing.T) {
	path := t.TempDir() + "/k.db"
	var rigs []*sameBodyRig
	for range 2 {
		db, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		r := &sameBodyRig{t: t, db: db, now: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
		r.restart()
		rigs = append(rigs, r)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if code := rigs[i%2].send("POST", "/once", "{}"); code != 200 {
				t.Errorf("answered %d", code)
			}
		})
	}
	wg.Wait()
	rigs[0].want(1)
}

// Off: nothing is kept in the new table, and the table's absence does not
// matter, so going back and forth between versions is safe.
func TestReviewSameBodyOffTouchesNothing(t *testing.T) {
	r := newSameBodyRig(t)
	r.s = New("", bus.NewLog(r.db, store.DefaultWorkspace, zap.NewNop()), r.db, zap.NewNop())
	r.s.SameBodyOnce(nil)
	if err := r.s.AddRoute(WebhookRoute{Path: "/once"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.DB().Exec("DROP TABLE webhook_bodies"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code := r.send("POST", "/once", "{}"); code != 200 {
			t.Errorf("answered %d", code)
		}
	}
	r.want(2)
	r.send("POST", "/once", "{}", "Webhook-Id", "d")
	r.send("POST", "/once", "{}", "Webhook-Id", "d")
	r.want(3)
}
