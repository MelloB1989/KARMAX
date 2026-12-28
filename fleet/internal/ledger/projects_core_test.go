package ledger

import (
	"testing"
	"time"
)

func shopDB(t *testing.T, tasks ...PlanTask) *DB {
	t.Helper()
	db := open(t)
	if err := db.PutProject(Project{ID: "shop", Repo: "shop", PlanPath: ".fleet/plan.yaml", Base: "main", Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	if err := db.ImportPlan("shop", Plan{Milestones: []Milestone{{ID: "m1", Ord: 1, Title: "M"}}, Tasks: tasks}, t0); err != nil {
		t.Fatal(err)
	}
	return db
}

func planTaskOf(t *testing.T, db *DB, id string) PlanTask {
	t.Helper()
	ts, err := db.PlanTasks("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range ts {
		if pt.ID == id {
			return pt
		}
	}
	t.Fatalf("no plan task %s", id)
	return PlanTask{}
}

func sp(s string) *string { return &s }

// A conditional update applies only while the plan task is as it was read.
func TestUpdatePlanTaskIfIsACompareAndSwap(t *testing.T) {
	t.Parallel()
	db := shopDB(t, PlanTask{ID: "api", Milestone: "m1", Title: "API", State: PlanReady})
	ok, err := db.UpdatePlanTaskIf("shop", "api", PlanTaskWas{State: PlanReady}, PlanTaskUpdate{State: sp(PlanWorking), Task: sp("T1"), Tries: new(2)}, t0)
	if err != nil || !ok {
		t.Fatalf("first swap: %v %v", ok, err)
	}
	ok, err = db.UpdatePlanTaskIf("shop", "api", PlanTaskWas{State: PlanReady}, PlanTaskUpdate{State: sp(PlanWorking), Task: sp("T2")}, t0)
	if err != nil || ok {
		t.Fatalf("a second swap from the same read went through: %v %v", ok, err)
	}
	if pt := planTaskOf(t, db, "api"); pt.Task != "T1" || pt.Tries != 2 {
		t.Fatalf("%+v", pt)
	}
	if ok, _ := db.UpdatePlanTaskIf("shop", "api", PlanTaskWas{State: PlanWorking, Task: "T1"}, PlanTaskUpdate{State: sp(PlanReady), Task: sp("")}, t0); !ok {
		t.Fatal("the swap from what it is now did not go through")
	}
}

// A task dropped and added back starts clean; a ready task that gains a dependency is planned again.
func TestImportPlanReaddedTaskStartsCleanAndNewDependsReplan(t *testing.T) {
	t.Parallel()
	api := PlanTask{ID: "api", Milestone: "m1", Title: "API"}
	web := PlanTask{ID: "web", Milestone: "m1", Title: "Web"}
	db := shopDB(t, api, web)
	_ = db.UpdatePlanTask("shop", "api", PlanTaskUpdate{State: sp(PlanReady), Task: sp("T1"), Session: sp("s1"), Handoff: sp("h"), Note: sp("n"), Tries: new(3), Undelivered: new(4), RetryAt: &t0}, t0)
	if pt := planTaskOf(t, db, "api"); pt.Undelivered != 4 || !pt.RetryAt.Equal(t0) {
		t.Fatalf("%+v", pt)
	}
	_ = db.UpdatePlanTask("shop", "web", PlanTaskUpdate{State: sp(PlanReady)}, t0)
	plan := Plan{Milestones: []Milestone{{ID: "m1", Ord: 1, Title: "M"}}, Tasks: []PlanTask{web}}
	if err := db.ImportPlan("shop", plan, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pt := planTaskOf(t, db, "api"); pt.State != PlanCancelled {
		t.Fatalf("dropped: %+v", pt)
	}
	plan.Tasks = []PlanTask{api, web}
	plan.Depends = []TaskLink{{Src: "web", Dst: "api"}}
	if err := db.ImportPlan("shop", plan, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pt := planTaskOf(t, db, "api"); pt.State != PlanPlanned || pt.Task != "" || pt.Session != "" || pt.Handoff != "" || pt.Note != "" || pt.Tries != 0 || pt.Undelivered != 0 || !pt.RetryAt.IsZero() {
		t.Fatalf("re-added: %+v", pt)
	}
	if pt := planTaskOf(t, db, "web"); pt.State != PlanPlanned {
		t.Fatalf("a ready task with a new dependency: %+v", pt)
	}
}

// What was told is kept; a prefix's keys not kept are forgotten, so they are told again.
func TestToldAndForgetTold(t *testing.T) {
	t.Parallel()
	db := shopDB(t)
	for i, want := range []bool{true, false} {
		if first, err := db.Told("shop", "loop:a,b", t0); err != nil || first != want {
			t.Fatalf("told #%d: %v %v", i, first, err)
		}
	}
	_, _ = db.Told("shop", "dead:1", t0)
	if err := db.ForgetTold("shop", "loop:", nil); err != nil {
		t.Fatal(err)
	}
	if first, _ := db.Told("shop", "loop:a,b", t0); !first {
		t.Fatal("a forgotten loop was not told again")
	}
	if first, _ := db.Told("shop", "dead:1", t0); first {
		t.Fatal("forgetting loops forgot another kind")
	}
	if err := db.ForgetTold("shop", "loop:", []string{"loop:a,b"}); err != nil {
		t.Fatal(err)
	}
	if first, _ := db.Told("shop", "loop:a,b", t0); first {
		t.Fatal("a kept loop was forgotten")
	}
}

// Retain keeps a message held for a plan task while the task is open.
func TestRetainKeepsMessagesHeldForAnOpenPlanTask(t *testing.T) {
	t.Parallel()
	db := shopDB(t, PlanTask{ID: "api", Milestone: "m1", Title: "API"})
	id, err := db.BeginRelay(Relay{From: "agent-03", To: PlanTaskAddr("shop", "api"), Text: "use v2", At: t0, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.HoldForTask(id); err != nil {
		t.Fatal(err)
	}
	r := Retention{EventsRaw: time.Hour, QuotaRaw: time.Hour, Relays: time.Hour, HostSamples: time.Hour}
	if err := db.Retain(t0.Add(48*time.Hour), r); err != nil {
		t.Fatal(err)
	}
	if ms, _ := db.PeerMessages(ThreadQuery{Project: "shop"}); len(ms) != 1 {
		t.Fatalf("held message aged out while its task is open: %+v", ms)
	}
	_ = db.UpdatePlanTask("shop", "api", PlanTaskUpdate{State: sp(PlanCancelled)}, t0)
	if err := db.Retain(t0.Add(48*time.Hour), r); err != nil {
		t.Fatal(err)
	}
	if ms, _ := db.PeerMessages(ThreadQuery{Project: "shop"}); len(ms) != 0 {
		t.Fatalf("kept after its task was cancelled: %+v", ms)
	}
}
