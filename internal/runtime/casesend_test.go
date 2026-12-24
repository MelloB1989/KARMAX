package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

// A case post is keyed by its case and its run: two runs of one case are two
// messages, a retried attempt of one run is the same.
func TestACasePostIsKeyedByItsRun(t *testing.T) {
	key := func(c, run string) string { return comms.SendKeyOf(caseSendCtx(context.Background(), c, run)) }
	if a, b := key("c1", "run-1"), key("c1", "run-2"); a == "" || a == b {
		t.Fatalf("two runs keyed %q and %q, want two keys", a, b)
	}
	if a, b := key("c1", "run-1"), key("c2", "run-1"); a == b {
		t.Fatalf("two cases keyed alike: %q", a)
	}
	if key("c1", "run-1") != key("c1", "run-1") {
		t.Fatal("one run keyed two ways")
	}
}
