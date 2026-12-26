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

// A GitLoom without a state table answers, so an outage before that answer is
// over, though nothing can be sent to end it.
func TestAnOutageEndsWhenGitLoomTurnsOutToBeOld(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		copied bool // GitLoom kept rows before the outage, so rows are marked as failing
		fail   func(*worktest.StateServer, bool)
	}{
		"down from the start": {false, (*worktest.StateServer).Down},
		"down after copying":  {true, (*worktest.StateServer).Down},
		"listing broken":      {false, (*worktest.StateServer).NoList},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if c.copied {
				r.step()
			}
			fails := func() {
				t.Helper()
				started := r.c.Now().Unix()
				if _, err := r.cp.Step(ctx); err == nil {
					t.Fatal("no error")
				}
				if s := r.e.Status(); s.StuckSince != started {
					t.Fatalf("stuck since %d, want %d", s.StuckSince, started)
				}
			}
			waits := func() {
				t.Helper()
				r.step()
				if s := r.e.Status(); !s.CopyWaits || s.StuckSince != 0 || s.Pending == 0 {
					t.Fatalf("%+v", s)
				}
			}
			r.busy()
			c.fail(r.srv, true)
			fails()

			// Down, then old.
			c.fail(r.srv, false)
			r.srv.Old(true)
			newItem(t, r.e, "e1")
			r.c.Add(6 * time.Minute)
			waits()

			// Old, then down, then old.
			r.srv.Down(true)
			r.c.Add(61 * time.Minute)
			fails()
			if !r.e.Status().CopyWaits {
				t.Fatal("the outage hid that GitLoom is old")
			}
			r.srv.Down(false)
			r.c.Add(6 * time.Minute)
			waits()

			// A new process finds the rows as the outage left them.
			r.restart()
			waits()

			// Old, then upgraded.
			r.srv.Old(false)
			r.c.Add(61 * time.Minute)
			r.step()
			r.same()
			if s := r.e.Status(); s.CopyWaits || s.StuckSince != 0 || s.Pending != 0 {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// Once GitLoom is known to have a state table, its faults are not put down to
// its age.
func TestAFaultAfterTheUpgradeIsNotTakenForAnOldGitLoom(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.srv.Old(true)
	r.cp = work.NewCopier(r.e, work.NewStateClient(r.srv.URL, "another-namespace", worktest.StateKey))
	r.busy()
	r.step()
	r.srv.Old(false)
	r.c.Add(61 * time.Minute)
	if _, err := r.cp.Step(ctx); err == nil {
		t.Fatal("no error")
	}
	if s := r.e.Status(); s.CopyWaits || s.StuckSince == 0 {
		t.Fatalf("%+v", s)
	}
}
