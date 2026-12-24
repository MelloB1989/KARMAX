package comms

import (
	"testing"
	"time"
)

// After a send whose outcome is unknown the operator answers "No. Do not send
// it again." Nothing they say but the reply they were asked for lets the
// message go again.
func TestReviewCh2FixesTheOperatorsNoLetsTheRepeatThrough(t *testing.T) {
	m, _, _ := twoRuns(t)
	unknownSend(t, m, owed)
	if _, err := m.Begin(WithRepeat(t.Context()), owed); err == nil {
		t.Fatal("sent again with nobody's word")
	}
	for _, said := range []string{"No. Do not send it again.", "No.", "Thanks. Did it reach Omar?", "Thanks", "Do not send it again!"} {
		if _, ok := m.ReleaseSend(said, time.Now().Add(time.Minute)); ok {
			t.Errorf("the operator said %q, and it is released", said)
		}
		if _, err := m.Begin(WithRepeatFor(t.Context(), "the operator asked"), owed); err == nil {
			t.Fatalf("the operator said %q, and it is sent again", said)
		}
	}
}
