package work_test

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// A namespace the key may not use (a key confined to another namespace, or a
// mistyped one) is refused with 400 invalid_namespace for every row alike. It
// is a fault of the setup, as a bad token is, and must not set every row
// aside for good.
func TestCopierWrongNamespaceSetsNothingAside(t *testing.T) {
	r := newRig(t)
	r.e = worktest.Open(t, r.st, r.c)
	r.cp = work.NewCopier(r.e, work.NewStateClient(r.srv.URL, "another-namespace", worktest.StateKey))
	r.busy()
	for range 20 {
		_, _ = r.cp.Step(ctx)
		r.c.Add(6 * time.Minute)
	}
	if s := r.e.Status(); s.Quarantined != 0 {
		t.Fatalf("a wrong namespace set %d rows aside for good: %v", s.Quarantined, s.Quarantine)
	}
}
