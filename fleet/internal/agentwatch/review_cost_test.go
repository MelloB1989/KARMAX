package agentwatch

import (
	"strings"
	"testing"
	"time"
)

// What a megabyte costs, in the processor's time, whatever else the machine does: under a second, as fleetd is
// built (cost_norace_test.go). No text of a transcript should take longer.
func TestReviewCost(t *testing.T) {
	for name, unit := range map[string]string{
		"code":   "func (m *Manager) token(ctx context.Context, name string) error { return m.db.Get(ctx, name) } // a line\n",
		"tokens": "token", "quotes": `password="`, "dash": "-", "mysql": "mysql ", "slashes": "a://", "plain": "words of a text that has nothing in it\n",
	} {
		s := strings.Repeat(unit, (1<<20)/len(unit))
		at := busy(t)
		Blank(s)
		took := busy(t) - at
		t.Logf("%-8s 1 MB: %v", name, took.Round(time.Millisecond))
		if took > costLimitSeconds*time.Second {
			t.Errorf("%s: %v for 1 MB", name, took)
		}
	}
}
