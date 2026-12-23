package work_test

import (
	"os"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// Known copier bugs, found against a real GitLoom, shown against the fake.
// They fail today; WORK_COPIER_BUGS=1 runs them. The copier is being changed
// on another branch, so the fix belongs there.
func knownBug(t *testing.T) {
	if os.Getenv("WORK_COPIER_BUGS") == "" {
		t.Skip("a known copier bug; WORK_COPIER_BUGS=1 runs it")
	}
}

// A namespace the key may not use (a key confined to another namespace, or a
// mistyped one) is refused with 400 invalid_namespace for every row alike. It
// is a fault of the setup, as a bad token is, and must not set every row
// aside for good.
func TestCopierWrongNamespaceSetsNothingAside(t *testing.T) {
	knownBug(t)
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
