package agent

import (
	"strings"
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

// Review: lanes off. A turn that finishes while its session closes has an
// answer; the operator should not hear both the answer and that it failed.
func TestReviewLanesOffTurnFinishingWhileClosingIsNotAlsoAFailure(t *testing.T) {
	s := &timedOut{down: true, unsure: true, late: &HarnessTurn{Available: true, Text: "the late answer"}}
	h := &heard{}
	r := laneAgent(t, "", h.listen)
	t.Cleanup(func() { _ = r.a.Stop() })
	if r.a.laneSet() != nil {
		t.Skip("lanes are on")
	}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	r.send(says(operatorChat, "alpha"))
	eventually(t, "answered", func() bool { return len(r.ledger(operatorChat)) > 0 })
	time.Sleep(500 * time.Millisecond)
	if got := r.ledger(operatorChat); len(got) != 1 || s.times() != 1 {
		t.Errorf("answered %q in %d runs", got, s.times())
	}
	for _, w := range h.all() {
		if strings.Contains(w, "couldn't finish") {
			t.Errorf("told %q", w)
		}
	}
}
