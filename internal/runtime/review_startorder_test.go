package runtime

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Review: a burst split over a restart. The first part was routed into its
// lane (its turn waiting out the quiet time) when the process stopped; the
// second came just before the stop and the router had not read it. After the
// restart the lanes take up the first part at agent Start, and the second is
// announced only when the router starts: the person should get one answer.
func TestReviewABurstSplitOverARestartIsAnsweredOnce(t *testing.T) {
	for _, mode := range []string{"", "shadow", "on"} {
		t.Run("KARMAX_WORK="+mode, func(t *testing.T) { reviewSplitOverRestart(t, mode) })
	}
}

func reviewSplitOverRestart(t *testing.T, mode string) {
	b := newBurstOf(t, mode, "no key")
	b.say(t, "p1", "p1", "the alpha part")
	within(t, 5*time.Second, "alpha routed", func() bool { return b.rt.reviewRouted(bus.SubAgentRouter) >= b.seqOf(t, "the alpha part") })
	var open int
	must(t, b.rt.store.DB().QueryRow(`SELECT COUNT(*) FROM lane_events WHERE event_id = ? AND status = 'open'`, b.ids["the alpha part"]).Scan(&open))
	if open != 1 {
		t.Fatalf("alpha is not waiting in its lane (%d open)", open)
	}
	b.stop(t)
	b.leave(t, "the bravo part")     // came before the stop; the router never read it
	b.startInOrder(t, 3*time.Second) // a restart longer than the quiet time
	b.heldAs(t, b.turns(t, 6*time.Second), []string{"the alpha part", "the bravo part"})
}
