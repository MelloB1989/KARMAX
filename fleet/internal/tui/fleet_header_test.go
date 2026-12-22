package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The header names the fleet; a switch's notice shows once, in the footer.
func TestTheHeaderNamesTheFleet(t *testing.T) {
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	notice := "now on tailnet office.example.com: fleetd runner-1"
	a := newApp(context.Background(), Options{Client: f, Version: "v0.3.0", NoAnim: true, Now: clock,
		Fleet: func() string { return "office.example.com · runner-1 · direct, LAN" },
		FleetNotice: func() string {
			n := notice
			notice = ""
			return n
		}})
	a.Init()
	a.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	s, _ := f.Watch(context.Background(), 0)
	_, cmd := a.Update(SnapshotMsg{Snap: s})
	for _, m := range drain(cmd) {
		a.Update(m)
	}
	lines := strings.Split(ansi.Strip(view(a)), "\n")
	if !strings.Contains(lines[0], "office.example.com · runner-1 · direct, LAN") || !strings.Contains(lines[0], "KARMAX ▸ fleetctl") {
		t.Fatalf("header %q", lines[0])
	}
	if v := ansi.Strip(view(a)); !strings.Contains(v, "now on tailnet office.example.com: fleetd runner-1") || strings.Contains(v, "▲") {
		t.Fatalf("no notice, or a warning:\n%s", v)
	}
	// Narrow: the fleet gives way before who you are and the clock.
	a.Update(tea.WindowSizeMsg{Width: 70, Height: 40})
	if top := ansi.Strip(strings.Split(view(a), "\n")[0]); strings.Contains(top, "runner-1") || !strings.Contains(top, "21:04") {
		t.Fatalf("narrow header %q", top)
	}
}

// drain runs cmd and the batches it returns, keeping the toasts.
func drain(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch m := cmd().(type) {
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range m {
			out = append(out, drain(c)...)
		}
		return out
	case ToastMsg:
		return []tea.Msg{m}
	}
	return nil
}
