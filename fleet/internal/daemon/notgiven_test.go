package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// oldRow is project shop as a fleetd that did not count failed hand-outs left it: plan task cart is ready with that note
// and no count, and its run T1 ended with that outcome, none with an empty one. named says that cart still names T1.
func oldRow(t *testing.T, outcome, note string, named bool) (*Fleet, *ledger.Project) {
	t.Helper()
	f, _, _, _ := projectFleet(t, takePlan)
	f.cfg.Projects.AutoDispatch = ptr(false)
	_, err := f.AddProject(t.Context(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0)
	ok(t, err)
	u := ledger.PlanTaskUpdate{Note: &note}
	if outcome != "" {
		ok(t, f.db.OpenTask("T1", "agent-05", "lead-shop", t0))
		ok(t, f.db.SetTaskPlan("T1", "shop", "m1", "cart"))
		ok(t, f.db.CloseTask("T1", after(1), outcome, "", ""))
		if named {
			u.Task = ptr("T1")
		}
	}
	ok(t, f.db.UpdatePlanTask("shop", "cart", u, after(1)))
	f.cfg.Projects.AutoDispatch = nil
	p, err := f.db.Project("shop")
	ok(t, err)
	return f, p
}

func cartReminder(t *testing.T, f *Fleet, p *ledger.Project, at time.Time) *leadItem {
	t.Helper()
	is, _, err := f.waitsForLead(*p, at)
	ok(t, err)
	if i := slices.IndexFunc(is, func(i leadItem) bool { return i.key == "ready:cart" }); i >= 0 {
		return &is[i]
	}
	return nil
}

func TestAHandOutThatFailedUncountedWaitsForSomebody(t *testing.T) {
	t.Parallel()
	const oldNote = "the brief of task T1 did not get through"
	for name, c := range map[string]struct {
		outcome, note string
		named, held   bool
	}{
		"both":               {outcome: "undelivered", note: oldNote, held: true},
		"both, still named":  {outcome: "undelivered", note: oldNote, named: true, held: true},
		"its run only":       {outcome: "undelivered", held: true},
		"lost":               {outcome: "lost", held: true},
		"stale":              {outcome: "stale", held: true},
		"its note only":      {note: "task T1 did not get through: login refused", held: true},
		"never handed out":   {},
		"another note":       {note: "the login page did not get through review"},
		"its run was done":   {outcome: "done"},
		"its run was failed": {outcome: "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, p := oldRow(t, c.outcome, c.note, c.named)
			for _, m := range []int{120, 121, 180} {
				f.advance(t.Context(), "shop", after(m))
			}
			pt := planTask(t, f, "cart")
			if !c.held {
				if pt.State != ledger.PlanWorking {
					t.Fatalf("not handed out: %+v", pt)
				}
				return
			}
			if pt.State != ledger.PlanReady || pt.Task != "" || pt.Undelivered != 0 {
				t.Fatalf("handed out, or counted: %+v", pt)
			}
			i := cartReminder(t, f, p, after(181))
			if i == nil || !strings.Contains(i.text, "could not be handed out") || !strings.HasPrefix(i.how, "Is its work done or running as another task?") {
				t.Fatalf("%+v", i)
			}
			pm, err := f.ProjectTime(t.Context(), "shop", after(181))
			ok(t, err)
			if !slices.ContainsFunc(pm.Waits, func(w fleetapi.TimeWait) bool {
				return w.Kind == fleetapi.TimeNotGiven && w.Item == "cart" && w.Open
			}) || slices.ContainsFunc(pm.Waits, func(w fleetapi.TimeWait) bool {
				return w.Kind == fleetapi.TimeReady && w.Item == "cart" && w.Open
			}) {
				t.Errorf("project time says another thing: %+v", pm.Waits)
			}
			if _, err := f.DispatchPlanTask(t.Context(), "shop", "cart", after(182)); err != nil {
				t.Fatal(err)
			}
			if pt := planTask(t, f, "cart"); pt.State != ledger.PlanWorking || !pt.RetryAt.IsZero() || pt.Note != "" {
				t.Errorf("by hand: %+v", pt)
			}
		})
	}
}

// Its lead ran it by hand while no agent was free: fleetd gives it out as soon as one is.
func TestOneRunByHandIsNotHeldBackAgain(t *testing.T) {
	t.Parallel()
	f, _ := oldRow(t, "undelivered", "the brief of task T1 did not get through", false)
	ok(t, f.db.UpdatePlanTask("shop", "cart", ledger.PlanTaskUpdate{RetryAt: ptr(after(100))}, after(100))) // as DispatchPlanTask leaves it
	f.advance(t.Context(), "shop", after(120))
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanWorking {
		t.Errorf("%+v", pt)
	}
}

// The work of one held back was done as another task: the link ends it, and fleetd never runs it.
func TestOneHeldBackTakesTheTaskThatDidItsWork(t *testing.T) {
	t.Parallel()
	f, p := oldRow(t, "undelivered", "the brief of task T1 did not get through", false)
	gives(t, f, "T9", "agent-05", "lead-shop", "shop")
	if _, err := takesTask(t, f, "T9"); err != nil {
		t.Fatal(err)
	}
	f.advance(t.Context(), "shop", after(6))
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanWorking || pt.Task != "T9" {
		t.Errorf("%+v", pt)
	}
	if i := cartReminder(t, f, p, after(40)); i != nil {
		t.Errorf("still told: %+v", i)
	}
}
