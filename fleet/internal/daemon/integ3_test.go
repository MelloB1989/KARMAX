package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A parked session's pick passes over the container it parked in when a sibling slot there holds another skill of the name.
func TestPickForPassesOverASlotWhoseSiblingHoldsTheSkillsName(t *testing.T) {
	f, _, _ := newSlots(t)
	withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := f.pickFor("agent-01", "", "operator", nil, t0); got != "agent-01:2" {
		t.Fatalf("without skills: %q, want the parked container's agent-01:2", got)
	}
	want := []taskSkill{{name: "go-service", source: "project/web", sum: "x"}}
	if got := f.pickFor("agent-01", "", "operator", want, t0); got == "agent-01:2" || got == "" {
		t.Fatalf("with web's go-service: %q, want a slot of agent-02", got)
	}
}

// A resume whose skills cannot go in parks the task again with the try counted, so it stops after maxTries.
func TestAResumeWhoseSkillsFailCountsATry(t *testing.T) {
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout, skills: [postgres]}]}]`)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	parked, sid := parkCheckout(t, f, boxes)
	for n, h := range homes {
		h.fail = errors.New("container gone")
		if err := f.setInstalled(n, nil); err != nil { // what dispatch installed is forgotten, so the resume installs again
			t.Fatal(err)
		}
	}
	merge(t, f, "cart", t0.Add(3*time.Minute))
	for i := 1; i <= maxTries; i++ {
		f.tickPlans(ctx, t0.Add(3*time.Minute))
		c := planTask(t, f, "checkout")
		if c.State != ledger.PlanParked || c.Session != sid || c.Tries != i {
			t.Fatalf("after resume %d: %+v, want parked with %d tries", i, c, i)
		}
	}
	f.tickPlans(ctx, t0.Add(4*time.Minute))
	if c := planTask(t, f, "checkout"); c.Tries != maxTries {
		t.Fatalf("tried past maxTries: %+v", c)
	}
	if open, _ := f.db.Tasks(true, parked, 0); len(open) != 0 {
		t.Fatalf("a reservation stays open: %+v", open)
	}
}
