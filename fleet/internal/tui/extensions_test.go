package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type fakeExts struct{ install string }

func (fakeExts) Extensions(context.Context) ([]fleetapi.Extension, error) { return nil, nil }
func (fakeExts) Transport(string) screen.Transport                        { return noTransport{} }
func (f fakeExts) Install() string                                        { return f.install }

type httpError int

func (httpError) Error() string { return "refused" }
func (e httpError) Status() int { return int(e) }

func extApp(t *testing.T, install string) (*App, *fleetapi.Fake) {
	t.Helper()
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	a := newApp(context.Background(), Options{Client: f, NoAnim: true, Now: clock, Ext: fakeExts{install},
		Screens: []screen.Spec{{Name: "Probe", Extension: "probe", New: func() screen.Screen { return &extProbe{} }}}})
	a.Init()
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	return a, f
}

func titles(a *App) string {
	var out []string
	for _, t := range a.visible() {
		out = append(out, t.Title())
	}
	return strings.Join(out, " ")
}

func TestAnExtensionsTabShowsWhileTheFleetHasIt(t *testing.T) {
	t.Parallel()
	a, f := extApp(t, "")
	snap(t, a, f)
	probe := []fleetapi.Extension{{Name: "probe", Screen: "Probe"}}
	if strings.Contains(titles(a), "Probe") {
		t.Fatal("it shows before the fleet has said so")
	}
	a.Update(extListMsg{gen: a.c.FleetGen, list: probe})
	if !strings.HasSuffix(titles(a), "Access Probe") {
		t.Fatalf("tabs: %s", titles(a))
	}
	press(a, "shift+tab") // from the first tab to the last
	if a.current().Title() != "Probe" || !strings.Contains(ansi.Strip(view(a)), "one line that is longer") {
		t.Fatalf("shown: %s", a.current().Title())
	}
	a.Update(extListMsg{gen: a.c.FleetGen, err: errors.New("away")})
	if a.current().Title() != "Probe" {
		t.Error("a failed ask took the tab away")
	}
	a.Update(extListMsg{gen: a.c.FleetGen}) // the right was taken
	if strings.Contains(titles(a), "Probe") || a.current().Title() != "Fleet" {
		t.Errorf("it stayed: %s, on %s", titles(a), a.current().Title())
	}
	a.Update(extListMsg{gen: a.c.FleetGen, list: probe})
	a.Update(FleetChangedMsg{})
	if strings.Contains(titles(a), "Probe") {
		t.Error("the old fleet's tab stayed after a switch")
	}
	a.Update(extListMsg{gen: a.c.FleetGen - 1, list: probe})
	if strings.Contains(titles(a), "Probe") {
		t.Error("the old fleet's late answer counts for the new one")
	}
}

// Somebody whose groups give them an extension, and not the fleet, sees its tab alone.
func TestAnExtensionWithoutTheFleet(t *testing.T) {
	t.Parallel()
	a, _ := extApp(t, "")
	a.Update(WatchErrMsg{Err: httpError(403)})
	if !strings.Contains(ansi.Strip(view(a)), "fleetd unreachable") {
		t.Error("a refusal is not shown to somebody with no extension")
	}
	a.Update(extListMsg{list: []fleetapi.Extension{{Name: "probe"}}})
	v := ansi.Strip(view(a))
	if titles(a) != "Probe" || !strings.Contains(v, "one line that is longer") || strings.Contains(v, "unreachable") {
		t.Errorf("tabs %q:\n%s", titles(a), v)
	}
	a.Update(WatchErrMsg{Err: errors.New("connection refused")}) // fleetd went away
	if !strings.Contains(ansi.Strip(view(a)), "unreachable") {
		t.Error("nothing says that fleetd is away")
	}
}

func TestAMissingScreenIsToldOnce(t *testing.T) {
	t.Parallel()
	a, f := extApp(t, "curl -fsSL http://100.64.0.1:7878/install.sh | sh")
	snap(t, a, f)
	list := []fleetapi.Extension{{Name: "releases", Screen: "Releases"}, {Name: "quiet"}}
	told := func() (out []string) {
		_, cmd := a.Update(extListMsg{gen: a.c.FleetGen, list: list})
		for _, m := range runCmd(cmd) {
			if x, ok := m.(ToastMsg); ok {
				out = append(out, x.Text)
			}
		}
		return out
	}

	if got := told(); len(got) != 1 || got[0] != "KARMAX has a screen Releases: get its fleetctl with curl -fsSL http://100.64.0.1:7878/install.sh | sh" {
		t.Errorf("told %q", got)
	}
	if got := told(); len(got) != 0 {
		t.Errorf("told again: %q", got)
	}
}
