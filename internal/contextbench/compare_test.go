package contextbench

import "testing"

func TestCompareFindsWorseAndBetter(t *testing.T) {
	before := &Result{Surfaces: []SurfaceResult{{Name: "s", Scores: Scores{Forbidden: 2, RequiredHit: 8, RequiredTotal: 10},
		Failing: map[string][]string{MetricForbidden: {"a", "b"}}}}}
	after := &Result{Surfaces: []SurfaceResult{{Name: "s", Scores: Scores{Forbidden: 1, RequiredHit: 7, RequiredTotal: 10},
		Failing: map[string][]string{MetricForbidden: {"b", "c"}}}}}
	d, _ := Compare(before, after)
	if !d.Worse() {
		t.Fatal("a lower required share and a new failure must be worse")
	}
	var better, worse int
	for _, c := range d.Changes {
		if c.Worse {
			worse++
		} else {
			better++
		}
	}
	if better != 1 || worse != 1 {
		t.Errorf("changes %+v", d.Changes)
	}
	if len(d.NewFailures["s"]) != 1 || d.NewFailures["s"][0] != "forbidden:c" || len(d.Fixed["s"]) != 1 {
		t.Errorf("new %v fixed %v", d.NewFailures, d.Fixed)
	}
	if d, _ := Compare(before, before); d.Worse() {
		t.Error("a run is not worse than itself")
	}
}

func TestCompareIgnoresKnownUnstableCases(t *testing.T) {
	before := &Result{Surfaces: []SurfaceResult{{Name: "s", Unstable: []string{"c"}}}}
	after := &Result{Surfaces: []SurfaceResult{{Name: "s", Failing: map[string][]string{MetricAbstain: {"c"}}}}}
	if d, _ := Compare(before, after); len(d.NewFailures["s"]) != 0 {
		t.Fatalf("new failures %v", d.NewFailures)
	}
}

func TestCompareRefusesTwoBackends(t *testing.T) {
	a := &Result{Backend: BackendLocal}
	b := &Result{Backend: BackendGitLoom}
	if _, err := Compare(a, b); err == nil {
		t.Fatal("comparing a local run with a GitLoom run must be refused")
	}
	if _, err := Compare(a, &Result{Backend: BackendLocal}); err != nil {
		t.Fatal(err)
	}
}
