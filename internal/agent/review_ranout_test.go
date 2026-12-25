package agent

import (
	"testing"
	"time"
)

// Review: two messages in one turn that runs out of time while the model
// works. The claim is that such a turn is not run again and the operator hears
// of it once; the batch is instead tried again in halves.
func TestReviewRanOutTurnOfSeveralIsNotRunAgainInParts(t *testing.T) {
	s := &timedOut{slow: true}
	h := &heard{}
	r := laneAgent(t, "10m", h.listen)
	t.Cleanup(func() {
		_ = r.a.Stop()
		r.a.laneSet().wait(5 * time.Second)
	})
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	r.send(posted("ops", "alpha"), posted("ops", "beta"))
	r.waitScreened(2)
	for i := 0; i < 6; i++ {
		r.clock.advance(time.Hour)
		time.Sleep(50 * time.Millisecond)
	}
	r.waitIdle()
	if n := s.times(); n != 1 {
		t.Errorf("the turn that ran out of time ran %d times, want 1", n)
	}
	if said := h.all(); len(said) != 1 {
		t.Errorf("told %d times: %q, want one notice", len(said), said)
	}
}
