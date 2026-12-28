package jevgate

import "testing"

// Whom a memory is for is only recorded; whether something is remembered at all
// must not wait for it.
func TestReviewPlacingTakesNothingFromCapture(t *testing.T) {
	const others = 300
	r := newRig(t, Limits{Calls: 1000})
	r.made(Decision, others)
	want := r.made(Capture, 1200)
	r = newRig(t, Limits{Calls: 1000})
	r.made(Decision, others)
	placed := r.made(Placing, 1200)
	if got := r.made(Capture, 1200); got < want {
		t.Errorf("capture may make %d calls, and %d once placing has made its %d", want, got, placed)
	}
}
