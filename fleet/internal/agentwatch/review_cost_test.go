package agentwatch

import (
	"strings"
	"testing"
	"time"
)

// What a megabyte costs, in the processor's time, whatever else the machine does. It fails above 3 s, which no text of a transcript should take.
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
		if took > 3*time.Second {
			t.Errorf("%s: %v for 1 MB", name, took)
		}
	}
}
