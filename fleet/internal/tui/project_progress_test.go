package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestProgressColorComesFromTheState(t *testing.T) {
	t.Parallel()
	th := NewTheme(true)
	names := map[any]string{th.Alert: "red", th.Amber: "amber", th.Green: "green", th.Cyan: "cyan", th.Dim: "muted"}
	for _, c := range []struct {
		name, state string
		tasks       map[string]int
		want        string
	}{
		{"0/N not started", "planned", map[string]int{"planned": 3, "ready": 1}, "muted"},
		{"0/N under way", "active", map[string]int{"planned": 3, "working": 1}, "cyan"},
		{"partial", "active", map[string]int{"merged": 2, "ready": 2}, "cyan"},
		{"partial at 75%", "active", map[string]int{"merged": 3, "working": 1}, "cyan"},
		{"partial at 95%", "active", map[string]int{"merged": 19, "review": 1}, "cyan"},
		{"N/N done", "done", map[string]int{"merged": 4}, "green"},
		{"N/N merged, state not moved yet", "planned", map[string]int{"merged": 4}, "green"},
		{"done with some abandoned", "done", map[string]int{"merged": 3, "cancelled": 1}, "green"},
		{"partial with some abandoned", "active", map[string]int{"merged": 1, "working": 1, "cancelled": 1}, "cyan"},
		{"all abandoned", "active", map[string]int{"cancelled": 2}, "red"},
		{"milestone abandoned", "cancelled", map[string]int{"merged": 1, "cancelled": 1}, "red"},
		{"blocked", "active", map[string]int{"merged": 2, "blocked": 1}, "red"},
		{"blocked and parked", "active", map[string]int{"blocked": 1, "parked": 1}, "red"},
		{"failed", "active", map[string]int{"merged": 2, "failed": 1}, "red"},
		{"parked", "active", map[string]int{"merged": 2, "parked": 1}, "amber"},
		{"done, then the plan grew", "done", map[string]int{"merged": 4, "planned": 1}, "cyan"},
		{"empty", "planned", nil, "muted"},
		{"empty and done", "done", nil, "green"},
	} {
		if got := names[progressColor(th, c.state, c.tasks)]; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// colorGolden is golden with the ANSI styles kept, escapes written as \e.
func colorGolden(t *testing.T, name, v string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	got := strings.ReplaceAll(v, "\x1b", `\e`) + "\n"
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file (go test -update rewrites it):\n%s", name, got)
	}
}

// barLines is the view's lines that hold a progress bar.
func barLines(v string) string {
	var out []string
	for _, l := range strings.Split(v, "\n") {
		if strings.ContainsAny(ansi.Strip(l), "█░") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestGoldenProgressColors(t *testing.T) {
	// Not parallel: see TestGoldenProjectViews.
	r := newRigged(fleetapi.RoleAdmin)
	r.detail = func(d *fleetapi.ProjectDetail) {
		d.Milestones[0].State, d.Summary.Milestones[0].State = "done", "done"
		d.Summary.Milestones[0].Done = d.Summary.Milestones[0].Total
		for i := range d.Tasks {
			if d.Tasks[i].Milestone == "m1" {
				d.Tasks[i].State = "merged"
			}
		}
	}
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Overview")
	v := barLines(view(a))
	th := a.c.Theme
	if green := barIn(th, th.Green, 100, 20); !strings.Contains(v, green) {
		t.Errorf("the completed milestone's bar is not green:\n%q", v)
	}
	colorGolden(t, "project_overview_done_color", v)

	ps := &projState{list: []fleetapi.ProjectSummary{
		{ID: "done", State: "active", Counts: map[string]int{"merged": 4, "cancelled": 1}, Milestones: []fleetapi.MilestoneSummary{{Done: 4, Total: 4}}},
		{ID: "partial", State: "active", Counts: map[string]int{"merged": 3, "working": 1}, Milestones: []fleetapi.MilestoneSummary{{Done: 3, Total: 4}}},
		{ID: "blocked", State: "active", Blocked: 1, Counts: map[string]int{"merged": 3, "blocked": 1}, Milestones: []fleetapi.MilestoneSummary{{Done: 3, Total: 4}}},
		{ID: "parked", State: "active", Counts: map[string]int{"merged": 3, "parked": 1}, Milestones: []fleetapi.MilestoneSummary{{Done: 3, Total: 4}}},
		{ID: "empty", State: "active"},
	}}
	colorGolden(t, "project_picker_color", barLines(ps.pickerView(&a.c, 100, 20)))
}
