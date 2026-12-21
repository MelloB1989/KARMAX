package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A run's project is filed before its brief goes in, so the task's first
// secret exec already sees it.
func TestARunFilesItsProjectBeforeTheBrief(t *testing.T) {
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
