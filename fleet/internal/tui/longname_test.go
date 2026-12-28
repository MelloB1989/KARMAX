package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// At 80x24 two projects of the longest ids that differ in the last letter only are told apart, and nothing runs over.
func TestTheLongestProjectIDAt80x24(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("p", fleetapi.MaxProjectID-1)
	r := newRigged(fleetapi.RoleAdmin)
	r.detail = func(d *fleetapi.ProjectDetail) {
		d.Summary.ID, d.Summary.Lead = id+"a", fleetapi.LeadPrefix+id+"a"
	}
	a := riggedApp(t, r, 80, 24)
	for _, tab := range []string{"Overview", "Board", "Threads", "Compute", "Approvals"} {
		goProjTab(t, a, tab)
		v := view(a)
		checkSize(t, v, 80, 24)
		if !strings.Contains(ansi.Strip(v), id+"a") {
			t.Errorf("%s does not name the project whole", tab)
		}
	}
	ps := a.proj
	ps.id = id + "a"
	checkSize(t, view(a), 80, 24)
	list := ps.list
	ps.id, ps.detail, ps.list = "", nil, []fleetapi.ProjectSummary{{ID: id + "a", LeadState: "idle"}, {ID: id + "b", LeadState: "busy"}}
	v := ansi.Strip(ps.pickerView(&a.c, 80, 20))
	ps.list = list
	if !strings.Contains(v, id+"a ") || !strings.Contains(v, id+"b ") || !strings.Contains(v, "merged") {
		t.Errorf("the picker does not tell them apart:\n%s", v)
	}
}

// So are their leads' sessions, on the Sessions tab.
func TestTheLongestLeadNamesOnTheDeskAt80x24(t *testing.T) {
	t.Parallel()
	a, f := leadApp(t, true)
	id := strings.Repeat("p", fleetapi.MaxProjectID-1)
	for _, end := range []string{"a", "b"} {
		if _, err := f.DeskCreate(context.Background(), fleetapi.DeskCreate{Name: fleetapi.LeadPrefix + id + end, Dir: "/home/op/code/api"}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := f.DeskWatch(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	a.Update(deskListMsg{list: l})
	onSession(t, a, fleetapi.LeadPrefix+id+"b")
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	v := view(a)
	checkSize(t, v, 80, 24)
	if s := ansi.Strip(v); !strings.Contains(s, "pa ") || !strings.Contains(s, "pb ") {
		t.Errorf("the sidebar does not tell them apart:\n%s", s)
	}
}
