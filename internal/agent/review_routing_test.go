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
		t.Fatalf("%d turns, want %d:\n%s", len(got), n, got[len(got)-1])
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
	if got := r.waitTurns(3); strings.Contains(got[1], "the third") || !strings.Contains(got[2], "the third") {
		t.Fatalf("shared a turn:\n%s", got[1])
	}
	r.waitIdle()
}

// Routing that takes longer than the quiet time holds nothing up, and the
// operator's first message starts at once.
func TestAWaitForRoutingEnds(t *testing.T) {
	r, routed := routedLate(t, "item-1")
	r.send(says(operatorChat, "the first"))
	r.waitTurns(1)
	r.waitIdle()
	release := busyQuiet(r)
	r.send(says(operatorChat, "the second"), says(operatorChat, "the third"))
	r.waitScreened(1)
	release()
	neverMore(t, r, 2)
	r.clock.advance(1900 * time.Millisecond)
	neverMore(t, r, 2)
	r.clock.advance(200 * time.Millisecond)
	if got := r.waitTurns(3); !strings.Contains(got[2], "the second") || strings.Contains(got[2], "the third") {
		t.Fatalf("after the quiet time:\n%s", got[2])
	}
	routed()
	r.waitTurns(4)
	r.waitIdle()
}
