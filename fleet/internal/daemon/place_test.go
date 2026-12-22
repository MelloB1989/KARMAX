package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// A run's project is filed before its brief goes in, so the task's first
// secret exec already sees it.
func TestARunFilesItsProjectBeforeTheBrief(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	var atBrief string
	boxes["agent-01"].onRelay = func() { atBrief, _ = f.db.TaskProject("T1") }
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Milestone: "m1", Item: "api", AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if atBrief != "shop" {
		t.Errorf("project when the brief went in = %q, want shop", atBrief)
	}
	if err := f.db.SetTaskPlan("T1", "shop", "m1", "api"); err != nil {
		t.Errorf("SetTaskPlan again: %v", err)
	}
	if p, _ := f.db.TaskProject("T1"); p != "shop" {
		t.Errorf("project = %q", p)
	}
}

// place claims a task's skills under runMu: a run to a sibling slot before
// the first one's install sees them and passes over the slot.
func TestPlaceClaimsTheSkillsBeforeTheInstall(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	want := []taskSkill{{name: "go-service", source: "project/shop", sum: "a"}}
	if _, err := f.place(RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", From: "operator", Project: "shop"}, want, t0); err != nil {
		t.Fatal(err)
	}
	if es, _ := f.db.TaskSkills("T1"); len(es) != 1 || es[0] != want[0].entry() {
		t.Errorf("T1's skills = %q", es)
	}
	p := f.pickWith("", "operator", "", nil, []taskSkill{{name: "go-service", source: "project/web", sum: "b"}}, t0)
	for _, c := range p.Candidates {
		if c.Agent == "agent-01:2" && (c.Eligible || !strings.Contains(c.Why, "T1")) {
			t.Errorf("agent-01:2: %+v", c)
		}
	}
}

// putProject files a project's row, as project create does.
func putProject(t *testing.T, f *Fleet, id string) {
	t.Helper()
	if err := f.db.PutProject(ledger.Project{ID: id, Repo: id, PlanPath: "plan.yaml", Base: "main", Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
}

// A project grant names a project that exists.
func TestAProjectGrantNeedsTheProject(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	if err := f.SecretGrantProject("openai", "nope", "operator", 0, t0); !errors.Is(err, ErrNoTask) {
		t.Fatalf("grant to an unknown project: %v", err)
	}
	putProject(t, f, "shop")
	if err := f.SecretGrantProject("openai", "shop", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
}

// undeliveredPlan is cart's fleet task placed on an agent and never briefed:
// fleetd stopped between place and deliver.
func undeliveredPlan(t *testing.T) (*Fleet, map[string]*box, string, string) {
	t.Helper()
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}]}]`)
	ctx := context.Background()
	f.cfg.Projects.AutoDispatch = ptr(false)
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	p, _ := f.db.Project("shop")
	id := "20261221-shop-cart-0000"
	if err := f.db.UpdatePlanTask("shop", "cart", ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: ptr(id)}, t0); err != nil {
		t.Fatal(err)
	}
	rep, err := f.place(RunRequest{Brief: "x", Repo: "shop", From: leadOf(*p), Task: id, AdminWork: true, Project: "shop", Milestone: "m1", Item: "cart"}, nil, t0)
	if err != nil {
		t.Fatal(err)
	}
	starting.Delete(skillKey{f, id}) // the restart forgot the run
	return f, boxes, rep.Agent, id
}

// An undelivered plan run on an idle agent is given its brief after briefGrace, once.
func TestAnUndeliveredPlanRunIsBriefedAgain(t *testing.T) {
	t.Parallel()
	f, boxes, agent, id := undeliveredPlan(t)
	ctx := context.Background()
	f.advance(ctx, "shop", t0.Add(time.Minute))
	if relayed(boxes[agent], "Task "+id) {
		t.Fatal("briefed again before briefGrace")
	}
	f.advance(ctx, "shop", t0.Add(5*time.Minute))
	if !relayed(boxes[agent], "Task "+id) {
		t.Fatalf("not briefed: %q", boxes[agent].snapshotCalls())
	}
	if c := planTask(t, f, "cart"); c.State != ledger.PlanWorking || c.Task != id {
		t.Fatalf("cart: %+v", c)
	}
	f.advance(ctx, "shop", t0.Add(10*time.Minute))
	n := 0
	for _, c := range boxes[agent].snapshotCalls() {
		if strings.HasPrefix(c, "relay ") && strings.Contains(c, "Task "+id) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("briefed %d times", n)
	}
}

// An undelivered plan run on a busy agent is closed undelivered and run again.
func TestAnUndeliveredPlanRunOnABusyAgentIsRequeued(t *testing.T) {
	t.Parallel()
	f, boxes, agent, id := undeliveredPlan(t)
	ctx := context.Background()
	set(f, agent, func(s *reconcile.State) { s.TurnOpen = true })
	f.advance(ctx, "shop", t0.Add(5*time.Minute))
	if relayed(boxes[agent], "Task "+id) {
		t.Fatal("a busy agent was briefed")
	}
	ft, _ := f.db.Task(id)
	if ft == nil || ft.Closed.IsZero() || ft.Outcome != "undelivered" {
		t.Fatalf("task: %+v", ft)
	}
	if c := planTask(t, f, "cart"); c.State != ledger.PlanReady {
		t.Fatalf("cart: %+v", c)
	}
	f.advance(ctx, "shop", t0.Add(10*time.Minute))
	if c := planTask(t, f, "cart"); c.State != ledger.PlanReady || c.Task != "" {
		t.Fatalf("not requeued: %+v", c)
	}
}
