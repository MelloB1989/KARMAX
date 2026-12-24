package workclaim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

const reviewSecret = "the door code is 4471B"

func reviewDelete(t *testing.T, r *rig, event string) {
	t.Helper()
	if err := r.st.ScrubWords(store.Scrub{Chat: "C1", EventIDs: []string{event}, Words: []string{reviewSecret}}); err != nil {
		t.Fatal(err)
	}
}

func reviewDocs(t *testing.T, r *rig) string {
	t.Helper()
	rows, err := r.st.DB().Query(`SELECT doc FROM work_deliveries`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return strings.Join(out, "\n")
}

// deletes takes the message back while its delivery is on the way.
type deletes struct {
	*rig
	during func()
}

func (d *deletes) Give(ctx context.Context, to work.Owner, m Message) error {
	if d.during != nil {
		d.during()
	}
	return d.rig.Give(ctx, to, m)
}

// Control: a delivery that waits loses the words.
func TestReviewCh2F3AWaitingDeliveryLosesTheDeletedWords(t *testing.T) {
	r := newRig(t)
	r.Desk = New(r.rec, r.st, Options{Hands: r, Now: r.clock.Now, Busy: func(work.Owner, string) bool { return true }})
	it := r.owned("e1", main_)
	r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, What: reviewSecret, Handler: task})
	if !strings.Contains(reviewDocs(t, r), "4471B") {
		t.Fatal("the words were never there")
	}
	reviewDelete(t, r, "e2")
	if got := reviewDocs(t, r); strings.Contains(got, "4471B") {
		t.Errorf("still there: %s", got)
	}
}

// The message is deleted while its delivery is being given: what is written
// after the attempt comes from memory, and puts the words back.
func TestReviewCh2F3ADeletionDuringTheGivingIsNotUndone(t *testing.T) {
	r := newRig(t)
	h := &deletes{rig: r}
	r.Desk = New(r.rec, r.st, Options{Hands: h, Now: r.clock.Now})
	it := r.owned("e1", main_)
	h.during = func() { reviewDelete(t, r, "e2") }
	r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, What: reviewSecret, Handler: task})
	if len(r.given) != 1 {
		t.Fatalf("given: %s", r.to())
	}
	if got := reviewDocs(t, r); strings.Contains(got, "4471B") {
		t.Errorf("deleted, and written back: %s", got)
	}
}

// Two events go as one: the first one's row then holds the words of both, and
// a deletion looks only in the row of its own event.
func TestReviewCh2F3ABurstLosesTheDeletedWords(t *testing.T) {
	for _, event := range []string{"e2", "e3"} {
		r := newRig(t)
		busy := true
		r.Desk = New(r.rec, r.st, Options{Hands: r, Now: r.clock.Now, Busy: func(work.Owner, string) bool { return busy }})
		it := r.owned("e1", main_)
		for _, e := range []string{"e2", "e3"} {
			what := "lunch at 1"
			if e == event {
				what = reviewSecret
			}
			r.Arrived(t.Context(), Arrival{Event: e, Item: it.ID, What: what, Handler: task})
			r.tick(5 * time.Second)
		}
		busy = false
		r.tick(busyAgain)
		r.tick(busyAgain)
		if len(r.given) != 1 {
			t.Fatalf("not one burst: %s", r.to())
		}
		reviewDelete(t, r, event)
		if got := reviewDocs(t, r); strings.Contains(got, "4471B") {
			t.Errorf("%s is deleted, its words stay in the other's row: %s", event, got)
		}
	}
}
