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

// AssignFree takes no agent from its work and no task id from whoever gave it; Assign, the operator's, still does.
func TestAssignFreeTakesNothingFromAnyone(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	ctx := context.Background()
	if err := errors.Join(f.Assign(ctx, "agent-01", "T-op", "operator", "", t0), f.db.OpenTask("T-pal", "agent-02", "pal@example.com", t0),
		f.db.CloseTask("T-pal", t0, "done", "", "")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		agent, task string
		want        error
		says        string
	}{
		{"agent-01", "T-new", ErrConflict, "holds open task T-op"},
		{"agent-02", "T-op", ErrForbidden, "taken"},
		{"agent-02", "T-pal", ErrForbidden, "taken"},
	} {
		if err := f.AssignFree(ctx, c.agent, c.task, "lead-shop", "x", t0); !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s to %s: %v", c.task, c.agent, err)
		}
	}
	if a, err := f.db.Task("T-op"); err != nil || a.Assigner != "operator" || a.Agent != "agent-01" || !a.Closed.IsZero() {
		t.Errorf("the operator's task: %+v %v", a, err)
	}
	// A done task's session is still up until its agent rotates.
	set(f, "agent-02", func(s *reconcile.State) { s.Task, s.Done = "T-pal", true })
	if err := f.AssignFree(ctx, "agent-02", "T-new", "lead-shop", "x", t0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "rotating") {
		t.Errorf("to a rotating agent: %v", err)
	}
	// A free one is taken, and its own open task may be given again.
	for range 2 {
		if err := f.AssignFree(ctx, "agent-03", "T-new", "lead-shop", "", t0); err != nil {
			t.Fatal(err)
		}
	}
	if a, err := f.db.Task("T-new"); err != nil || a.Assigner != "lead-shop" || a.Agent != "agent-03" {
		t.Errorf("the lead's: %+v %v", a, err)
	}
	if err := f.Assign(ctx, "agent-03", "T-op2", "operator", "", t0); err != nil {
		t.Errorf("the operator's, over a busy agent: %v", err)
	}
}

// A task of another project is answered as one that is not there, to a merge and to a block.
func TestAnotherProjectsTaskIsAnsweredAsNoTask(t *testing.T) {
	t.Parallel()
	f, _, _, _ := shop(t, twoTasks)
	ctx := context.Background()
	if err := errors.Join(f.db.OpenTask("T-web", "agent-05", "lead-web", t0), f.db.SetTaskPlan("T-web", "web", "", ""), f.db.CloseTask("T-web", t0, "done", "", "")); err != nil {
		t.Fatal(err)
	}
	refused := func(id string) string {
		_, err := f.RequestMerge(ctx, fleetapi.MergeRequest{Project: "shop", Task: id, Queue: true, From: "lead-shop"}, t0)
		if !errors.Is(err, ErrNoTask) {
			t.Errorf("merge %s: %v", id, err)
		}
		agent, _ := onPlanTask(t, f, "checkout")
		_, berr := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "web/" + id, Reason: "x"}, t0)
		if !errors.Is(berr, ErrBadInput) {
			t.Errorf("block on %s: %v", id, berr)
		}
		return strings.ReplaceAll(errors.Join(err, berr).Error(), id, "<task>")
	}
	if x, y := refused("T-web"), refused("T-none"); x != y {
		t.Errorf("another project's: %s\nnone: %s", x, y)
	}
}

func TestAnotherProjectsPlanTaskIsAnsweredAsNone(t *testing.T) {
	t.Parallel()
	f, _, _, _ := shop(t, twoTasks)
	if err := errors.Join(f.db.PutProject(ledger.Project{ID: "web", Repo: "web", State: ledger.ProjectActive}),
		f.db.ImportPlan("web", ledger.Plan{Milestones: []ledger.Milestone{{Project: "web", ID: "m1"}}, Tasks: []ledger.PlanTask{{Project: "web", ID: "pages", Milestone: "m1", Title: "pages"}}}, t0)); err != nil {
		t.Fatal(err)
	}
	if _, pt, err := f.planTaskFor("", "web/pages", t0); err != nil || pt.Project != "web" {
		t.Fatalf("the other project's plan task: %+v %v", pt, err)
	}
	agent, _ := onPlanTask(t, f, "checkout")
	block := func(on string) string {
		_, err := f.Block(context.Background(), fleetapi.BlockRequest{From: agent, On: "web/" + on, Reason: "x"}, t0)
		if err == nil {
			t.Fatalf("blocked on web/%s", on)
		}
		return strings.ReplaceAll(err.Error(), on, "<task>")
	}
	if x, y := block("pages"), block("nowhere"); x != y {
		t.Errorf("another project's: %s\nnone: %s", x, y)
	}
}

// A peer refused because the receiver reviews a merge is not told which.
func TestATellToAReviewerNamesNoTask(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, strings.Replace(mergePlan, `risky: ["migrations/**"]`, `risky: []`, 1))
	author := r.cartAgent(t)
	r.reported(t, "cart.go", "package cart\n")
	r.rotate()
	if _, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", Queue: true, From: "lead-shop"}, r.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	m := r.merge(t)
	rt, err := r.f.db.Task(m.ReviewTask)
	if err != nil {
		t.Fatal(err)
	}
	err = r.f.TellKind(context.Background(), author, rt.Agent, "hi", "", r.tick())
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "reviewing a merge") || strings.Contains(err.Error(), m.ReviewTask) {
		t.Errorf("%v (the review is %s)", err, m.ReviewTask)
	}
}

// An agent waits only on its own ask; another's is answered as one that is not there.
func TestAnothersApprovalIsAnsweredAsNone(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.Karmax = struct{ Gateway }{}
	var said []string
	for _, a := range []ledger.Approval{{Agent: "agent-05", Task: "T5", Tool: "x"}, {Agent: "agent-03", Task: "T3", Kind: ledger.ApprovalView}} {
		a.At, a.Expires = t0, t0.Add(time.Hour)
		if _, err := f.db.AddApproval(a); err != nil {
			t.Fatal(err)
		}
	}
	for id := range int64(3) {
		_, err := f.AwaitApproval(context.Background(), Requester{Name: "agent-03", Task: "T3"}, id+1)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("approval %d: %v", id+1, err)
		}
		said = append(said, strings.ReplaceAll(err.Error(), string(rune('1'+id)), "<id>"))
	}
	if said[0] != said[2] || said[1] != said[2] {
		t.Errorf("%q", said)
	}
}
