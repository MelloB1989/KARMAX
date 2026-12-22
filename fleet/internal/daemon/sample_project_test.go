package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/plan"
)

// The sample project's plan, as fleetd imports it from the base: its milestones, tasks, skills, depends_on and settings.
func TestSampleProjectPlanImports(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "examples", "sample-project")
	data, err := os.ReadFile(filepath.Join(dir, "plan.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f, _, _, repo := projectFleet(t, "")
	f.cfg.Projects.AutoDispatch = ptr(false)
	repo.set("c1", "plan.yaml", string(data))
	s, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Note != "" || s.PlanCommit != "c1" || s.Counts[ledger.PlanReady] != 2 || s.Counts[ledger.PlanPlanned] != 2 {
		t.Fatalf("summary: %+v", s)
	}

	ms, err := f.db.Milestones("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	var got [][3]string
	for _, m := range ms {
		got = append(got, [3]string{m.ID, m.Title, m.Contract})
	}
	if want := [][3]string{{"m1", "Counting", "specs/count.md"}, {"m2", "Top words", "specs/top-words.md"}}; !slices.Equal(got, want) {
		t.Fatalf("milestones: %v, want %v", got, want)
	}

	ts, err := f.db.PlanTasks("wordcount", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id, milestone, state string
		skills               []string
	}{
		{"count-chars", "m1", ledger.PlanReady, nil},
		{"wc-flags", "m1", ledger.PlanPlanned, []string{"go-cli"}},
		{"stopwords", "m2", ledger.PlanReady, nil},
		{"wc-json", "m2", ledger.PlanPlanned, nil},
	}
	if len(ts) != len(want) {
		t.Fatalf("tasks: %+v", ts)
	}
	for i, w := range want {
		pt := ts[i]
		if pt.ID != w.id || pt.Milestone != w.milestone || pt.State != w.state || !slices.Equal(pt.Skills, w.skills) {
			t.Errorf("task %d: %s in %s, %s, skills %v; want %s in %s, %s, skills %v", i, pt.ID, pt.Milestone, pt.State, pt.Skills, w.id, w.milestone, w.state, w.skills)
		}
	}

	links, err := f.db.Links("wordcount", true)
	if err != nil {
		t.Fatal(err)
	}
	var deps []string
	for _, l := range links {
		if l.Kind == ledger.LinkDependsOn {
			deps = append(deps, l.Src+"->"+l.Dst)
		}
	}
	slices.Sort(deps)
	if want := []string{"wc-flags->count-chars", "wc-json->stopwords", "wc-json->wc-flags"}; !slices.Equal(deps, want) {
		t.Fatalf("depends_on: %v, want %v", deps, want)
	}

	p, err := f.db.Project("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	set, err := plan.ReadSettings(p.Settings)
	if err != nil {
		t.Fatal(err)
	}
	var checks []string
	for _, c := range set.Checks {
		checks = append(checks, c.Name+": "+c.Run)
	}
	if set.Project != "wordcount" || set.Specs != "specs" || !slices.Equal(checks, []string{"vet: go vet ./...", "test: go test -race ./..."}) ||
		!slices.Contains(set.Risky, "go.mod") {
		t.Fatalf("settings: %+v", set)
	}

	// Every brief that names a file names one the sample has.
	for _, pt := range ts {
		if briefPath.MatchString(pt.Brief) {
			if _, err := os.Stat(filepath.Join(dir, pt.Brief)); err != nil {
				t.Errorf("task %s: brief %s: %v", pt.ID, pt.Brief, err)
			}
		}
	}
}
