package daemon

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const takePlan = `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout, depends_on: [cart]}]}]`

// takeFleet is project shop whose plan task cart is ready after 3 runs that did not get through, and whose lead gave the
// work to agent-05 as the ordinary task T9.
func takeFleet(t *testing.T) (*Fleet, *fakeDesk) {
	t.Helper()
	f, _, d, _ := projectFleet(t, takePlan)
	f.cfg.Projects.AutoDispatch = ptr(false)
	if _, err := f.AddProject(t.Context(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.UpdatePlanTask("shop", "cart", ledger.PlanTaskUpdate{Undelivered: ptr(3), Note: ptr("task T1 did not get through: login refused")}, t0); err != nil {
		t.Fatal(err)
	}
	gives(t, f, "T9", "agent-05", "lead-shop", "shop")
	return f, d
}

func gives(t *testing.T, f *Fleet, task, agent, from, project string) {
	t.Helper()
	if err := f.assign(agent, task, from, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetTaskPlan(task, project, "", ""); err != nil {
		t.Fatal(err)
	}
}

func takesTask(t *testing.T, f *Fleet, by string) (*fleetapi.PlanTask, error) {
	t.Helper()
	return f.TakePlanTask(t.Context(), "shop", "cart", fleetapi.PlanTaskBy{By: by, From: "lead-shop"}, after(5))
}

func reports(t *testing.T, f *Fleet, text string) {
	t.Helper()
	if err := f.TellKind(t.Context(), "agent-05", "lead-shop", text, "", after(1)); err != nil {
		t.Fatal(err)
	}
}

func TestAPlanTaskTakesTheTaskThatDoesItsWork(t *testing.T) {
	t.Parallel()
	mergeIn := func(state string) func(*testing.T, *Fleet) {
		return func(t *testing.T, f *Fleet) {
			id, err := f.db.AddMerge(ledger.Merge{Project: "shop", Task: "T9", Repo: "shop", Branch: "b", Base: "main", At: t0})
			if err == nil {
				err = f.db.UpdateMerge(id, ledger.MergeUpdate{State: &state, Merged: ptr(after(2))}, after(2))
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		before func(*testing.T, *Fleet)
		want   string
	}{
		"open":             {func(*testing.T, *Fleet) {}, ledger.PlanWorking},
		"reported":         {func(t *testing.T, f *Fleet) { reports(t, f, "did: it\nneeds: none\ndone") }, ledger.PlanReview},
		"reported blocked": {func(t *testing.T, f *Fleet) { reports(t, f, "blocked.\non: T3") }, ledger.PlanWorking},
		"done": {func(t *testing.T, f *Fleet) {
			if err := f.Done("agent-05", "T9", "done", "fleet/agent-05/cart", "", after(2)); err != nil {
				t.Fatal(err)
			}
		}, ledger.PlanReview},
		"queued": {mergeIn(ledger.MergeWaiting), ledger.PlanQueued},
		"merged": {mergeIn(ledger.MergeMerged), ledger.PlanMerged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := takeFleet(t)
			c.before(t, f)
			got, err := takesTask(t, f, "T9")
			if err != nil || got.State != c.want || got.Task != "T9" || got.Agent != "agent-05" {
				t.Fatalf("%+v, %v", got, err)
			}
			pt := planTask(t, f, "cart")
			if pt.State != c.want || pt.Task != "T9" || pt.Undelivered != 0 || !strings.Contains(pt.Note, "T9, said by lead-shop at 8 Oct 12:05 UTC") {
				t.Errorf("%+v", pt)
			}
			if item, err := f.db.TaskItem("T9"); err != nil || item != "cart" {
				t.Errorf("filed under %q, %v", item, err)
			}
			ms, err := f.db.Merges("shop", false)
			if err != nil || slices.ContainsFunc(ms, func(m ledger.Merge) bool { return m.Item != "cart" }) {
				t.Errorf("merges %+v, %v", ms, err)
			}
			ns, err := f.ProjectNotes("shop", "cart T9 handed", 1, 10)
			if err != nil || !slices.ContainsFunc(ns, func(n ledger.ProjectNote) bool {
				return n.Ref == "taken:cart" && n.By == "lead-shop" && strings.Contains(n.Text, "T9")
			}) {
				t.Errorf("notes %+v, %v", ns, err)
			}
			if again, err := takesTask(t, f, "T9"); err != nil || again.State != c.want {
				t.Errorf("said twice: %+v, %v", again, err)
			}
			// It goes on as any other: nothing runs it again, and what waited for it goes on once it merged.
			f.cfg.Projects.AutoDispatch = ptr(true)
			f.advance(t.Context(), "shop", after(20))
			if pt := planTask(t, f, "cart"); pt.State != c.want || pt.Task != "T9" {
				t.Errorf("after a tick: %+v", pt)
			}
			if next := planTask(t, f, "checkout"); (next.Task != "") != (c.want == ledger.PlanMerged) {
				t.Errorf("checkout: %+v", next)
			}
		})
	}
}

func TestATakenTaskClosesAsAnyOther(t *testing.T) {
	t.Parallel()
	f, _ := takeFleet(t)
	reports(t, f, "did: it\nneeds: none\ndone")
	if _, err := takesTask(t, f, "T9"); err != nil {
		t.Fatal(err)
	}
	if err := f.Followup(t.Context(), "T9", "lead-shop", "also -race", after(6)); err != nil {
		t.Fatal(err)
	}
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanWorking {
		t.Errorf("after a follow-up: %+v", pt)
	}
	if err := f.Done("agent-05", "T9", "done", "fleet/agent-05/cart", "", after(7)); err != nil {
		t.Fatal(err)
	}
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanReview || pt.Task != "T9" {
		t.Errorf("after it is done: %+v", pt)
	}
}

func TestATakenTasksBranchMergesForThePlanTask(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, takePlan)
	agent, run := onPlanTask(t, r.f, "cart")
	if err := r.f.Close(agent, run, "undelivered", "", "", r.tick()); err != nil {
		t.Fatal(err)
	}
	if err := r.f.db.UpdatePlanTask("shop", "cart", ledger.PlanTaskUpdate{State: ptr(ledger.PlanReady), Task: ptr("")}, r.tick()); err != nil {
		t.Fatal(err)
	}
	gives(t, r.f, "T9", "agent-05", "lead-shop", "shop")
	r.work(t, "fleet/agent-05/basket", "basket.go", "package shop\n")
	if err := r.f.Done("agent-05", "T9", "done", "fleet/agent-05/basket", "", r.tick()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.TakePlanTask(t.Context(), "shop", "cart", fleetapi.PlanTaskBy{By: "T9", From: "lead-shop"}, r.tick()); err != nil {
		t.Fatal(err)
	}
	if m := r.queue(t); m.Item != "cart" || m.Task != "T9" || m.Branch != "fleet/agent-05/basket" {
		t.Fatalf("%+v", m)
	}
}

func TestWhatAPlanTaskDoesNotTake(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		by     string
		before func(*testing.T, *Fleet)
		want   error
	}{
		"no such task":          {"T0", nil, ErrNoTask},
		"another project's":     {"T8", func(t *testing.T, f *Fleet) { gives(t, f, "T8", "agent-03", "lead-web", "web") }, ErrNoTask},
		"a guest's":             {"T8", func(t *testing.T, f *Fleet) { gives(t, f, "T8", "agent-03", "ram@example.com", "shop") }, ErrForbidden},
		"a review of fleetd's":  {"T8", func(t *testing.T, f *Fleet) { gives(t, f, "T8", "agent-03", fleetdAgent, "shop") }, ErrForbidden},
		"another plan task's":   {"T9", func(t *testing.T, f *Fleet) { ok(t, f.db.SetTaskPlan("T9", "shop", "m1", "checkout")) }, ErrConflict},
		"given up without work": {"T9", func(t *testing.T, f *Fleet) { ok(t, f.Close("agent-05", "T9", "cancelled", "", "", after(1))) }, ErrConflict},
		"for one that is at work": {"T9", func(t *testing.T, f *Fleet) {
			ok(t, f.db.UpdatePlanTask("shop", "cart", ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: ptr("T7")}, t0))
		}, ErrConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := takeFleet(t)
			if c.before != nil {
				c.before(t, f)
			}
			was := planTask(t, f, "cart")
			if _, err := takesTask(t, f, c.by); !errors.Is(err, c.want) {
				t.Errorf("%v, want %v", err, c.want)
			}
			if pt := planTask(t, f, "cart"); fmt.Sprint(pt) != fmt.Sprint(was) {
				t.Errorf("it moved: %+v", pt)
			}
		})
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A ready plan task that could not be handed out may be done already: the reminder asks that first, and is over with the link.
func TestTheReminderOfOneNotHandedOutAsksWhetherItsWorkIsDone(t *testing.T) {
	t.Parallel()
	f, _ := takeFleet(t)
	p, err := f.db.Project("shop")
	ok(t, err)
	ready := func(at time.Time) *leadItem {
		is, _, err := f.waitsForLead(*p, at)
		ok(t, err)
		if i := slices.IndexFunc(is, func(i leadItem) bool { return i.key == "ready:cart" }); i >= 0 {
			return &is[i]
		}
		return nil
	}
	i := ready(after(20))
	if i == nil || !strings.Contains(i.text, "could not be handed out (task T1 did not get through: login refused)") ||
		!strings.HasPrefix(i.how, "Is its work done or running as another task? Then: fleetctl project task shop cart --by <task>. Else: fleetctl project dispatch shop cart") {
		t.Fatalf("%+v", i)
	}
	if _, err := takesTask(t, f, "T9"); err != nil {
		t.Fatal(err)
	}
	if i := ready(after(40)); i != nil {
		t.Errorf("still told: %+v", i)
	}
}
