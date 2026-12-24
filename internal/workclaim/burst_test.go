package workclaim

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

func TestAnUnsureEventGoesToTheOwnerMarked(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, What: "a message", Handler: main_, Unsure: true, Others: []string{"w_other"}})
	if len(r.given) != 1 {
		t.Fatalf("given: %s", r.to())
	}
	m := r.given[0].m
	if !m.Unsure || len(m.Others) != 1 || !strings.Contains(m.Say, "w_other") || !strings.Contains(m.Say, "karmax work settle "+it.ID+" e2") {
		t.Fatalf("not marked unsure: %+v", m)
	}
}

func TestNewsForABusyOwnerGoesAsOne(t *testing.T) {
	r := newRig(t)
	busy := true
	r.Desk = New(r.rec, r.st, Options{Hands: r, Now: r.clock.Now, Busy: func(to work.Owner, item string) bool { return busy }})
	it := r.owned("e1", main_)
	for _, e := range []string{"e2", "e3", "e4"} {
		r.Arrived(t.Context(), Arrival{Event: e, Item: it.ID, What: "said " + e, Handler: task})
		r.tick(5 * time.Second)
	}
	if len(r.given) != 0 {
		t.Fatalf("a second turn began beside a running one: %s", r.to())
	}
	busy = false
	r.tick(busyAgain)
	r.tick(busyAgain)
	if len(r.given) != 1 {
		t.Fatalf("not one burst: %s", r.to())
	}
	m := r.given[0].m
	for _, e := range []string{"said e2", "said e3", "said e4"} {
		if !strings.Contains(m.About, e) {
			t.Errorf("the burst lacks %q: %q", e, m.About)
		}
	}
	if len(m.Burst) != 2 {
		t.Errorf("burst: %v", m.Burst)
	}
	// A turn that never ends holds news back for busyMost at most.
	busy = true
	r.Arrived(t.Context(), Arrival{Event: "e5", Item: it.ID, What: "said e5", Handler: task})
	r.tick(busyMost - busyAgain)
	if len(r.given) != 1 {
		t.Fatalf("given beside a running turn: %s", r.to())
	}
	r.tick(busyAgain)
	r.tick(busyAgain)
	if len(r.given) != 2 {
		t.Fatalf("held past busyMost: %s", r.to())
	}
	// Each of them is over: nothing is given again.
	r.tick(time.Hour)
	if len(r.given) != 2 {
		t.Errorf("given again: %s", r.to())
	}
}
