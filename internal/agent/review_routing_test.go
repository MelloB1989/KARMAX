package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// routedLate is lanes whose third message takes long to be put on its item.
func routedLate(t *testing.T, item string) (r *laneRig, routed func()) {
	gate := make(chan struct{})
	r = laneAgent(t, "2s", func(a *Agent) {
		a.SetItemResolver(func(ctx context.Context, e bus.Event) string {
			if text, _ := e.Payload["content"].(string); strings.Contains(text, "third") {
				select {
				case <-gate:
				case <-ctx.Done():
				}
				return item
			}
			return "item-1"
		})
	})
	return r, func() { close(gate) }
}

// busyQuiet is busyWith for lanes that wait for quiet.
func busyQuiet(r *laneRig) (release func()) {
	release = r.session.hold()
	n := len(r.session.turns())
	r.send(posted("elsewhere", "occupying"))
	r.waitScreened(1)
	r.clock.advance(3 * time.Second)
	r.waitTurns(n + 1)
	return release
}

// neverMore gives the lanes time to start a turn they should not.
func neverMore(t *testing.T, r *laneRig, n int) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	if got := r.session.turns(); len(got) != n {
		t.Fatalf("%d turns, want %d:\n%s", len(got), n, strings.Join(got, "\n"))
	}
}

// Three messages of one person: the second's turn does not start while the
// third, already here, is being put on its item.
func TestATurnWaitsForAMessageBeingRouted(t *testing.T) {
	for _, item := range []string{"item-1", ""} {
		r, routed := routedLate(t, item)
		release := busyQuiet(r)
		r.send(says(operatorChat, "the second"), says(operatorChat, "the third"))
		r.waitScreened(1)
		release()
		neverMore(t, r, 1)
		routed()
		if got := r.waitTurns(2); !inOrder(got[1], "the second", "the third") {
			t.Fatalf("item %q:\n%s", item, got[1])
		}
		r.waitIdle()
		neverMore(t, r, 2)
	}
}

// One that lands on another item goes its own way.
func TestAMessageOnAnotherItemGoesItsOwnWay(t *testing.T) {
	r, routed := routedLate(t, "item-2")
	release := busyQuiet(r)
	r.send(says(operatorChat, "the second"), says(operatorChat, "the third"))
	r.waitScreened(1)
	release()
	neverMore(t, r, 1)
	routed()
	if got := r.waitTurns(3); strings.Contains(own(got[1]), "the third") || !strings.Contains(own(got[2]), "the third") {
		t.Fatalf("shared a turn:\n%s", got[1])
	}
	r.waitIdle()
}

// Routing that takes longer than the quiet time holds the operator's turn for
// the message being routed, no longer than MaxWait from the first: it starts
// the moment the third is placed, or at MaxWait if placing never ends, and
// nothing is lost.
func TestAWaitForRoutingEnds(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		r, routed := routedLate(t, "item-1")
		r.send(says(operatorChat, "the first"))
		r.waitTurns(1)
		r.waitIdle()
		release := busyQuiet(r)
		r.send(says(operatorChat, "the second"), says(operatorChat, "the third"))
		r.waitScreened(1)
		release()
		r.clock.advance(2100 * time.Millisecond)
		neverMore(t, r, 2)
		if !hangs {
			routed()
			if got := r.waitTurns(3); !inOrder(got[2], "the second", "the third") {
				t.Fatalf("once placed:\n%s", got[2])
			}
			r.waitIdle()
			neverMore(t, r, 3)
			continue
		}
		maxWait := r.a.laneSet().cfg.MaxWait
		r.clock.advance(maxWait - 5*time.Second)
		neverMore(t, r, 2)
		r.clock.advance(3 * time.Second)
		if got := r.waitTurns(3); !strings.Contains(got[2], "the second") || strings.Contains(own(got[2]), "the third") {
			t.Fatalf("at MaxWait:\n%s", got[2])
		}
		routed() // placed at last: its own turn, once
		got := r.waitTurns(4)
		r.waitIdle()
		neverMore(t, r, 4)
		if !strings.Contains(own(got[3]), "the third") {
			t.Fatalf("the third is lost:\n%s", got[3])
		}
	}
}

// The router has it and is still deciding who acts on it: the lane has not
// seen it, and its chat's turn waits all the same.
func TestATurnWaitsForAMessageNotYetInItsLane(t *testing.T) {
	for _, sent := range []bool{true, false} {
		r := laneAgent(t, "2s", nil)
		// Every message is dated by the rig's clock, the one the lane reads: a
		// date of the real clock is ever behind it once it was advanced, and
		// the third then counted as come 1.5s before it did.
		dated := func(e bus.Event) bus.Event { e.Timestamp = r.clock.Now(); return e }
		second := dated(posted("friend", "the second"))
		r.send(second)
		r.waitScreened(1)
		r.clock.advance(1500 * time.Millisecond)
		third := dated(posted("friend", "the third"))
		decided := r.a.Coming(third)
		other := r.a.Coming(dated(posted("somebody", "elsewhere")))
		r.clock.advance(600 * time.Millisecond)
		neverMore(t, r, 0)
		if sent {
			r.send(third)
			r.waitScreened(2)
		}
		decided()
		r.clock.advance(2 * time.Second)
		if got := r.waitTurns(1); strings.Contains(own(got[0]), "the third") != sent {
			t.Fatalf("sent %v:\n%s", sent, got[0])
		}
		other()
		r.waitIdle()
		neverMore(t, r, 1)
	}
}

// Nor does it wait for one whose placing never ends.
func TestAMessageNeverDecidedHoldsNothingUp(t *testing.T) {
	r := laneAgent(t, "2s", nil)
	r.send(posted("friend", "the second"))
	r.waitScreened(1)
	r.clock.advance(1500 * time.Millisecond)
	defer r.a.Coming(posted("friend", "the third"))()
	r.clock.advance(2100 * time.Millisecond)
	r.waitTurns(1)
}
