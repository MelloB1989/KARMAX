package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestTheKARMAXWordmarkIsAsDrawn(t *testing.T) {
	t.Parallel()
	want := []string{
		"██  ██  ████  █████  ██   ██  ████  ██  ██",
		"██ ██  ██  ██ ██  ██ ███ ███ ██  ██  ████ ",
		"████   ██████ █████  ██ █ ██ ██████   ██  ",
		"██ ██  ██  ██ ██ ██  ██   ██ ██  ██  ████ ",
		"██  ██ ██  ██ ██  ██ ██   ██ ██  ██ ██  ██",
	}
	for _, n := range []string{"KARMAX", "karmax"} {
		if got := wordmark(n); !slices.Equal(got, want) {
			t.Errorf("%s:\n%s", n, strings.Join(got, "\n"))
		}
	}
}

func TestEveryCharacterOfANameHasItsOwnLetter(t *testing.T) {
	t.Parallel()
	seen := map[string]rune{}
	for _, r := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 -" {
		g, ok := font[r]
		if !ok {
			t.Errorf("no letter for %q", r)
			continue
		}
		for _, row := range g {
			if lipgloss.Width(row) != lipgloss.Width(g[0]) {
				t.Errorf("%q has rows of several widths", r)
			}
			if strings.Trim(row, "█ ") != "" {
				t.Errorf("%q has another block: %q", r, row)
			}
		}
		k := strings.Join(g[:], "\n")
		if o, dup := seen[k]; dup {
			t.Errorf("%q and %q look the same", o, r)
		}
		seen[k] = r
	}
}

func TestSplashesWithAnyName(t *testing.T) {
	t.Parallel()
	th := NewTheme(true)
	for _, name := range []string{"I", "-", "Nyx", "Ira 2", "Quartz-409", "MMMMMMMMMM"} {
		for _, sz := range [][2]int{{1, 1}, {12, 9}, {17, 9}, {80, 24}, {120, 40}} {
			want := splashView(th, name, 0, 1, bootAnim, sz[0], sz[1])
			for i, s := range splashes {
				for n := 0; n <= bootAnim; n++ {
					checkSize(t, splashView(th, name, i, 3, n, sz[0], sz[1]), sz[0], sz[1])
				}
				if got := splashView(th, name, i, 9, bootAnim, sz[0], sz[1]); got != want {
					t.Errorf("%s of %q at %v ends on another frame", s.name, name, sz)
				}
			}
			full := strings.Contains(ansi.Strip(want), splashSub)
			if full != splashFits(name, sz[0], sz[1]) {
				t.Errorf("%q at %v: caption shown %v", name, sz, full)
			}
			if !full && sz[0] >= 12 && !strings.Contains(ansi.Strip(want), name) {
				t.Errorf("%q at %v: the small splash has no name", name, sz)
			}
		}
	}
	if !splashFits("Quartz-409", 80, 24) || splashFits("MMMMMMMMMM", 80, 24) {
		t.Error("what fits 80 columns is wrong")
	}
}

func TestTheFleetsNameIsShownAndFollowsASwitch(t *testing.T) {
	t.Parallel()
	name := "Nyx"
	fl := newFakeFleets()
	a := newApp(context.Background(), Options{Client: fleetapi.NewFake(fleetapi.RoleAdmin, clock), NoAnim: true, Now: clock,
		Fleets: fl, Name: func() string { return name }})
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	shows := func(want string) {
		t.Helper()
		v := a.View()
		if s := ansi.Strip(view(a)); !strings.Contains(s, want) || strings.Contains(s, custom.DefaultName) || v.WindowTitle != want+" ▸ fleetctl" {
			t.Errorf("want %s: title %q\n%s", want, v.WindowTitle, s)
		}
	}
	shows("Nyx")
	name = "Ira"
	a.Update(FleetChangedMsg{})
	shows("Ira")
}

func TestANameChangedOnTheFleetIsTakenOnceConnected(t *testing.T) {
	t.Parallel()
	asked := 0
	a := newApp(context.Background(), Options{Client: fleetapi.NewFake(fleetapi.RoleAdmin, clock), Now: clock,
		Rand: func(int) int { return 0 }, Fleets: newFakeFleets(),
		Name:        func() string { return "Nyx" },
		RefreshName: func(context.Context) string { asked++; return "Ira" }})
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	ask := a.refreshName() // as the first snapshot does
	if ask == nil || asked != 0 {
		t.Fatalf("asked %d times outside its command", asked)
	}
	if a.refreshName() != nil {
		t.Error("one fleet is asked twice")
	}
	if !a.booting {
		t.Fatal("no splash")
	}
	splash := view(a)
	answer := ask()
	a.Update(answer)
	if view(a) != splash {
		t.Error("the splash changed its name midway")
	}
	a.booting = false
	if v := a.View(); v.WindowTitle != "Ira ▸ fleetctl" || !strings.Contains(ansi.Strip(view(a)), "Ira") {
		t.Errorf("title %q", v.WindowTitle)
	}
	a.Update(FleetChangedMsg{})
	a.Update(answer) // the fleet before's, late
	if a.c.name() != "Nyx" {
		t.Errorf("an old fleet's answer named the new one %q", a.c.name())
	}
	if a.refreshName() == nil {
		t.Error("the new fleet is not asked")
	}
}

func TestTheFirstSnapshotAsksForTheName(t *testing.T) {
	t.Parallel()
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	a := newApp(context.Background(), Options{Client: f, NoAnim: true, Now: clock, RefreshName: func(context.Context) string { return "Ira" }})
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if a.nameAsked != 0 {
		t.Fatal("asked before the connection")
	}
	snap(t, a, f)
	if a.nameAsked != 1 {
		t.Error("the first snapshot did not ask")
	}
}
