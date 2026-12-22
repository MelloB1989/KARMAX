package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// With auto_dispatch off, a failed check leaves the plan task ready with the
// failure as its handoff, tells the lead, and starts nothing.
func TestASendBackRespectsAutoDispatchOff(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, strings.Replace(mergePlan, `"go test ./..."`, `"make test-fail"`, 1))
	r.reported(t, "cart.go", "package cart\n")
	m := r.queue(t)
	r.f.cfg.Projects.AutoDispatch = ptr(false)
	tasks, _ := r.f.db.Tasks(false, "", 0)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.rotate()
	r.f.tickMerges(context.Background(), r.tick())
	if m = r.merge(t); m.CI != ledger.GateFailed {
		t.Fatalf("a failed check: %+v", m)
	}
	pt := planTask(t, r.f, "cart")
	if pt.State != ledger.PlanReady || pt.Task != "" || !strings.Contains(pt.Handoff, "make test-fail") {
		t.Fatalf("the plan task: %+v, want ready with the failure as its handoff", pt)
	}
	if !r.told("auto_dispatch is off") {
		t.Fatalf("lead: %v", r.desk.toldLead())
	}
	r.f.tickMerges(context.Background(), r.tick())
	if after, _ := r.f.db.Tasks(false, "", 0); len(after) != len(tasks) {
		t.Fatalf("a task started: %d tasks, was %d", len(after), len(tasks))
	}
	if pt := planTask(t, r.f, "cart"); pt.State != ledger.PlanReady {
		t.Fatalf("plan task moved: %+v", pt)
	}
}
