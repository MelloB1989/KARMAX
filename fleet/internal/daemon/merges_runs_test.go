package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// secondRun starts another run of the cart plan task beside the reported one, as a send-back once did; it returns its task.
func (r *mergeRig) secondRun(t *testing.T) *ledger.Task {
	t.Helper()
	p, err := r.f.db.Project("shop")
	if err != nil {
		t.Fatal(err)
	}
	pt := planTask(t, r.f, "cart")
	if err := r.f.dispatch(context.Background(), *p, &pt, "", r.tick()); err != nil {
		t.Fatal(err)
	}
	ft, err := r.f.db.Task(planTask(t, r.f, "cart").Task)
	if err != nil || !ft.Closed.IsZero() {
		t.Fatalf("second run: %+v %v", ft, err)
	}
	return ft
}

func TestASendBackGoesToTheOpenRunNotANewOne(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, strings.Replace(mergePlan, `"go test ./..."`, `"make test-fail"`, 1))
	r.reported(t, "cart.go", "package cart\n")
	r.f.cfg.Merge.Review = ptr(false) // the other agent is free for the second run
	r.rotate()
	m := r.queue(t)
	run := r.secondRun(t)
	tasks, _ := r.f.db.Tasks(false, "", 0)
	r.runChecks()
	r.f.tickMerges(context.Background(), r.tick())
	if m = r.merge(t); m.CI != ledger.GateFailed {
		t.Fatalf("a failed check: %+v", m)
	}
	if !relayed(r.boxes[run.Agent], "sent branch "+m.Branch+" back") {
		t.Fatalf("the open run was not told: %v", r.boxes[run.Agent].snapshotCalls())
	}
	if after, _ := r.f.db.Tasks(false, "", 0); len(after) != len(tasks) {
		t.Fatalf("%d tasks, was %d: a send-back started a new run", len(after), len(tasks))
	}
	if pt := planTask(t, r.f, "cart"); pt.Task != run.ID {
		t.Fatalf("the plan task moved off its open run: %+v", pt)
	}
}

func TestAMergedPlanTaskSupersedesItsOtherOpenRuns(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.rotate()
	m := r.queue(t)
	r.review(t, "VERDICT: pass")
	r.rotate()
	run := r.secondRun(t)
	r.runChecks()
	r.f.tickMerges(context.Background(), r.tick())
	if _, err := r.mergeNow(); err != nil {
		t.Fatal(err)
	}
	if m = r.merge(t); m.State != ledger.MergeMerged {
		t.Fatalf("not merged: %+v", m)
	}
	pt := planTask(t, r.f, "cart")
	if pt.State != ledger.PlanMerged || pt.Task != m.Task {
		t.Fatalf("the plan task: %+v, want merged on %s", pt, m.Task)
	}
	ft, _ := r.f.db.Task(run.ID)
	if ft.Closed.IsZero() || ft.Outcome != "superseded" {
		t.Fatalf("the other run: %+v, want closed superseded", ft)
	}
	if !relayed(r.boxes[run.Agent], "closed as superseded") {
		t.Fatalf("its agent was not told: %v", r.boxes[run.Agent].snapshotCalls())
	}
	if mt, _ := r.f.db.Task(m.Task); mt.Outcome != "merged" {
		t.Fatalf("the merged task: %+v", mt)
	}
}
