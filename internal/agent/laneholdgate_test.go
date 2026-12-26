package agent

import (
	"testing"
	"time"
)

// heldFor is how long holdLanes holds, on a fake clock, when open is called
// after openAfter (never when negative).
func heldFor(t *testing.T, a *Agent, c *fakeClock, openAfter time.Duration, open func()) time.Duration {
	t.Helper()
	start := c.Now()
	var released time.Time
	a.holdLanes(c, func() {
		if released.IsZero() {
			released = c.Now()
		}
	})
	if openAfter >= 0 {
		c.advance(openAfter)
		open()
	}
	for i := 0; i < 1000 && released.IsZero(); i++ {
		c.advance(time.Second)
	}
	if released.IsZero() {
		t.Fatal("the hold never ended")
	}
	return released.Sub(start)
}

func TestAHoldRunsOutOnlyOnceTheGateOpens(t *testing.T) {
	r := NewRegistry(nil, nil, nil)
	r.holds.close() // StartAll
	a := &Agent{holdGate: &r.holds}
	if got := heldFor(t, a, newFakeClock(), 20*time.Second, r.OpenLaneHolds); got != 20*time.Second+laneHold {
		t.Errorf("held %v, want %v after the gate opened", got, 20*time.Second+laneHold)
	}
}

func TestAHoldWhoseGateNeverOpensStillEnds(t *testing.T) {
	r := NewRegistry(nil, nil, nil)
	r.holds.close()
	a := &Agent{holdGate: &r.holds}
	if got := heldFor(t, a, newFakeClock(), -1, nil); got != laneHoldUnopened {
		t.Errorf("held %v, want %v", got, laneHoldUnopened)
	}
}

func TestAnAgentThatStartsAfterTheGateOpenedHoldsFromItsOwnStart(t *testing.T) {
	r := NewRegistry(nil, nil, nil)
	r.holds.close()
	r.OpenLaneHolds()
	r.holds.close() // a later StartAll does not shut it again
	a := &Agent{holdGate: &r.holds}
	if got := heldFor(t, a, newFakeClock(), -1, nil); got != laneHold {
		t.Errorf("held %v, want %v", got, laneHold)
	}
}

func TestAnAgentOutsideARegistryHoldsFromItsOwnStart(t *testing.T) {
	if got := heldFor(t, &Agent{}, newFakeClock(), -1, nil); got != laneHold {
		t.Errorf("held %v, want %v", got, laneHold)
	}
}

// A gate that opens late, after a long start, still gives the hold its whole
// laneHold from then: the fallback for a gate that never opens is not a limit.
func TestAHoldWhoseGateOpensLateStillRunsItsWholeTime(t *testing.T) {
	r := NewRegistry(nil, nil, nil)
	r.holds.close()
	a := &Agent{holdGate: &r.holds}
	late := laneHoldUnopened - laneHold/3
	if got := heldFor(t, a, newFakeClock(), late, r.OpenLaneHolds); got != late+laneHold {
		t.Errorf("held %v, want %v after the gate opened at %v", got, late+laneHold, late)
	}
}
