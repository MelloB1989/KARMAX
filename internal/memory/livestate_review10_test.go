package memory

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
)

// Kept while the switch was off, an event has no tracker's words. After a
// known state it leaves that state in doubt: the older one is not the one now.
func TestReview10AnEventKeptWhileSwitchedOffLeavesDoubt(t *testing.T) {
	liveOn(t)
	got := toldOf06(t, work.RefPR, "acme/api#12", "acme/api#12 is stuck.",
		said06{what: "github pull_request opened", came: 1, at: 1},
		said06{what: "github pull_request closed", came: 2, old: true})
	if strings.Contains(got, "is open since") {
		t.Errorf("closed while the switch was off: %q", got)
	}
}
