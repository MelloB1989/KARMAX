package daemon

import (
	"context"
	"testing"
)

// Who a reply can reach; tell refuses anyone else.
func TestCanAnswer(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	if err := f.Assign(context.Background(), "agent-03", "T1", "review-1", "", t0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		ok   bool
	}{
		{"agent-05", true}, {"karmax", true}, {"operator", true}, {"ram@example.com", true}, {"fleetd", true}, // whose words nobody else may tell
		{"review-1", true}, // it gave a task, so it has an inbox
		{"fleet-setup", false}, {"", false},
	} {
		if got := f.CanAnswer(c.name); got != c.ok {
			t.Errorf("%q: can answer %v, want %v", c.name, got, c.ok)
		}
		if err := f.Tell(context.Background(), c.name, "agent-03", "x", t0); (err == nil) != (c.ok && c.name != fleetdAgent) {
			t.Errorf("tell from %q: %v, want ok %v", c.name, err, c.ok)
		}
	}
}
