package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

var (
	rowA = FleetChoice{Tailnet: "example-a.ts.net", Label: "home", Host: "build-a", Reached: testNow.Add(-2 * time.Minute), Current: true}
	rowB = FleetChoice{Tailnet: "example-b.ts.net", Host: "runner-b"}
)

func TestTheFleetKeyIsOnlyThereWithTwoFleets(t *testing.T) {
	for _, c := range []struct {
		name string
		fl   Fleets
		open bool
	}{{"following none", nil, false}, {"one fleet", newFakeFleets(rowA), false}, {"two fleets", newFakeFleets(rowA, rowB), true}} {
		t.Run(c.name, func(t *testing.T) {
			a, _ := switchApp(t, c.fl)
			press(a, "?")
			help := ansi.Strip(view(a))
			press(a, "esc")
			if strings.Contains(help, "switch fleets") != c.open {
				t.Fatalf("help:\n%s", help)
			}
			press(a, "F")
			if (a.picker != nil) != c.open {
				t.Fatalf("picker open %v", a.picker != nil)
			}
		})
	}
}

func TestThePickerSwitchesAndWaitsForTheFleet(t *testing.T) {
	fl := newFakeFleets(rowA, rowB)
	a, _ := switchApp(t, fl)
	press(a, "F")
	v := ansi.Strip(view(a))
	for _, want := range []string{"Fleets", "example-a.ts.net", "home", "build-a", "reached 2m ago", "example-b.ts.net", "runner-b", "never reached", "⏎ switch"} {
		if !strings.Contains(v, want) {
			t.Fatalf("no %q in\n%s", want, v)
		}
	}
	press(a, "down")
	cmd := a.key(keyMsg("enter"))
	if a.switching != "example-b.ts.net" || !strings.Contains(ansi.Strip(view(a)), "switching to example-b.ts.net…") {
		t.Fatal("no pending state")
	}
	if again := a.key(keyMsg("enter")); again != nil {
		t.Fatal("a second switch while one is pending")
	}
	msgs := runCmd(cmd)
	if len(msgs) != 1 || !slices.Equal(fl.asked, []string{"example-b.ts.net"}) {
		t.Fatalf("msgs %v asked %v", msgs, fl.asked)
	}
	a.Update(msgs[0])
	if a.picker != nil || a.switching != "" {
		t.Fatal("still open or pending after the fleet answered")
	}
}

func TestAFailedSwitchShowsTheCommand(t *testing.T) {
	fl := newFakeFleets(rowA, rowB)
	fl.err = errors.New("no Tailscale account here shows tailnet example-b.ts.net (it lists a1a1 example-a.ts.net): run tailscale switch <ID> of its account, or tailscale login to add it")
	a, _ := switchApp(t, fl)
	press(a, "F", "down")
	a.Update(runCmd(a.key(keyMsg("enter")))[0])
	if a.picker == nil || a.switching != "" {
		t.Fatal("the picker closed, or the switch is still pending")
	}
	if v := ansi.Strip(view(a)); !strings.Contains(v, "run tailscale switch <ID> of its account") {
		t.Fatalf("no command in\n%s", v)
	}
	// Narrow, it wraps whole and the keys stay.
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	v := ansi.Strip(view(a))
	flat := strings.Join(strings.Fields(strings.ReplaceAll(v, "│", " ")), " ")
	if !strings.Contains(flat, "run tailscale switch <ID> of its account, or tailscale login to add it") || !strings.Contains(v, "⏎ switch") {
		t.Fatalf("cut:\n%s", v)
	}
}

func TestEscKeepsASwitchGoing(t *testing.T) {
	fl := newFakeFleets(rowA, rowB)
	fl.hold = make(chan struct{})
	a, _ := switchApp(t, fl)
	press(a, "F", "down")
	cmd := a.key(keyMsg("enter"))
	press(a, "esc")
	if top := strings.Split(ansi.Strip(view(a)), "\n")[0]; a.picker != nil || !strings.Contains(top, "switching to example-b.ts.net…") {
		t.Fatalf("picker %v, header %q", a.picker, top)
	}
	fl.err = errors.New("tailscale switch failed (exit status 1): run tailscale switch b2b2")
	close(fl.hold)
	a.Update(runCmd(cmd)[0])
	if v := ansi.Strip(view(a)); a.picker == nil || !strings.Contains(v, "run tailscale switch b2b2") {
		t.Fatalf("no command in\n%s", v)
	}
}

func TestEnterOnTheCurrentFleetDoesNotSwitch(t *testing.T) {
	fl := newFakeFleets(rowA, rowB)
	a, _ := switchApp(t, fl)
	press(a, "F")
	msgs := runCmd(a.key(keyMsg("enter")))
	if len(msgs) != 1 || msgs[0] != (ToastMsg{Text: "already on example-a.ts.net"}) || len(fl.asked) != 0 || a.picker != nil {
		t.Fatalf("msgs %v asked %v", msgs, fl.asked)
	}
}

func TestThePickerTakesTheKeys(t *testing.T) {
	a, _ := switchApp(t, newFakeFleets(rowA, rowB))
	press(a, "F")
	was := a.active
	press(a, "2", "tab")
	if a.active != was || a.picker == nil {
		t.Fatalf("active %d, was %d", a.active, was)
	}
	if cmd := a.key(keyMsg("q")); cmd != nil || a.picker != nil {
		t.Fatal("q did not just close the picker")
	}
}
