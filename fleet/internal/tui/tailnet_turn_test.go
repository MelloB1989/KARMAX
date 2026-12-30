package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/charmbracelet/x/ansi"
)

// turn puts this machine on another tailnet, and gives what the app says of it.
func turn(a *App, fl *fakeFleets, tailnet string) string {
	fl.goTo(tailnet)
	_, cmd := a.Update(tailnetMsg{})
	return saidIn(runCmd(cmd))
}

func archiveOf(a *App) *archiveTab {
	for _, t := range a.allTabs() {
		if t, ok := t.(*archiveTab); ok {
			return t
		}
	}
	return nil
}

func saidIn(msgs []tea.Msg) string {
	var out []string
	for _, m := range msgs {
		if s, ok := m.(ToastMsg); ok {
			out = append(out, s.Text)
		}
	}
	return strings.Join(out, "\n")
}

func TestADeskWithSomethingOpenStaysWhenTheTailnetChanges(t *testing.T) {
	desk := func(a *App) *deskTab { d, _ := a.desk(); return d }
	for name, open := range map[string]func(a *App){
		"typing":            func(a *App) { desk(a).mode = typeMode },
		"a form":            func(a *App) { desk(a).openForm(&a.c) },
		"a question":        func(a *App) { desk(a).ask = &askLine{} },
		"F":                 func(a *App) { a.openPicker("") },
		"a session shown":   func(a *App) { desk(a).View(&a.c, 160, 40); desk(a).mgr.get("api", 80, 24) },
		"one being opened":  func(a *App) { desk(a).opening++ },
		"the archive's ask": func(a *App) { archiveOf(a).confirm = "proj-a" },
	} {
		t.Run(name, func(t *testing.T) {
			fl := newFakeFleets(FleetChoice{Tailnet: "net-a", Current: true})
			a, cc := switchApp(t, fl)
			desk(a).Update(FrameMsg{}, &a.c)
			open(a)
			gen, client, binds := a.c.FleetGen, a.c.Client, cc.binds.Load()
			if said := turn(a, fl, "net-b"); strings.Count(said, "gone") != 1 || !strings.Contains(said, "net-b") {
				t.Fatalf("said %q", said)
			}
			if said := turn(a, fl, "net-c"); said != "" {
				t.Fatalf("said again: %q", said)
			}
			if len(fl.followed) != 0 || a.c.FleetGen != gen || a.c.Client != client || cc.binds.Load() != binds || a.following || a.landed {
				t.Fatalf("it left: followed %q", fl.followed)
			}
			desk(a).mode, desk(a).form, desk(a).ask, desk(a).opening, a.picker, archiveOf(a).confirm = navMode, nil, nil, 0, nil, ""
			if turn(a, fl, "net-b"); len(fl.followed) != 0 {
				t.Fatal("closing it was taken for leave to go")
			}
			if !a.canSwitch() {
				t.Fatal("F does not open with one saved fleet")
			}
			if said := turn(a, fl, ""); !strings.Contains(said, "back") || a.stayed != "" || a.c.FleetGen != gen {
				t.Fatalf("back on its tailnet: said %q, generation %d", said, a.c.FleetGen)
			}
		})
	}
}

func TestTheBareListFollowsAndWaitsForAKey(t *testing.T) {
	fl := newFakeFleets(FleetChoice{Tailnet: "net-a", Current: true})
	a, _ := switchApp(t, fl)
	turn(a, fl, "net-b")
	if !slices.Equal(fl.followed, []string{"net-b"}) {
		t.Fatalf("followed %q", fl.followed)
	}
	acts := func(when string) {
		t.Helper()
		tab := a.active
		press(a, "n", "x", "2", "F", "q")
		a.Update(tea.PasteMsg{Content: "ls\n"})
		if d, _ := a.desk(); a.active != tab || a.picker != nil || d.form != nil {
			t.Fatalf("%s: a key acted", when)
		}
	}
	acts("on the way")
	fl.alone = true
	fl.held = ""
	a.Update(FleetChangedMsg{})
	acts("there")
	lines := strings.Split(ansi.Strip(view(a)), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "⏎ goes on") {
		t.Fatalf("the last line is %q", last)
	}
	if _, cmd := a.Update(keyMsg("ctrl+c")); cmd == nil {
		t.Fatal("ctrl+c does not end it")
	}
	press(a, "enter")
	if a.landed {
		t.Fatal("⏎ does not go on")
	}
	tab := a.active
	if press(a, "2"); a.active == tab {
		t.Fatal("no key acts after ⏎")
	}
}

// A person's own switch waits for no key.
func TestAChosenFleetWaitsForNoKey(t *testing.T) {
	fl := newFakeFleets()
	a, _ := switchApp(t, fl)
	a.Update(FleetChangedMsg{})
	if a.landed {
		t.Fatal("it waits for a key")
	}
}

// Tailscale changes between the key that opens a session and the session.
func TestTheTailnetChangesWhileASessionIsOpened(t *testing.T) {
	fl := newFakeFleets(FleetChoice{Tailnet: "net-a", Current: true})
	a, _ := switchApp(t, fl)
	d, _ := a.desk()
	d.list = &fleetapi.DeskList{Sessions: []fleetapi.DeskSession{{Name: "api", Dir: "/home/op/code", Workspace: "main"}}}
	d.active, d.focus = "main", map[string]string{"main": "api"}
	gen := a.c.FleetGen
	if cmd := d.shellHere(&a.c); cmd == nil || d.opening != 1 {
		t.Fatalf("opening %d", d.opening)
	}
	turn(a, fl, "net-b")
	a.Update(deskMadeMsg{err: errors.New("cut off"), gen: gen})
	if d.opening != 0 || len(fl.followed) != 0 || a.stayed != "net-b" || a.c.FleetGen != gen {
		t.Fatalf("opening %d, followed %q, stayed %q", d.opening, fl.followed, a.stayed)
	}
}

// A session that has the whole terminal is open, whichever is told first.
func TestTheTailnetChangesInAnAttachedSession(t *testing.T) {
	for _, first := range []string{"the change", "the end"} {
		fl := newFakeFleets(FleetChoice{Tailnet: "net-a", Current: true})
		a, _ := switchApp(t, fl)
		a.attached = true
		fl.goTo("net-b")
		msgs := []tea.Msg{tailnetMsg{}, attachedMsg{ToastMsg{Text: "back from api"}}}
		if first == "the end" {
			slices.Reverse(msgs)
		}
		for _, m := range msgs {
			_, cmd := a.Update(m)
			runCmd(cmd)
		}
		if len(fl.followed) != 0 || a.stayed != "net-b" || a.attached {
			t.Fatalf("%s first: followed %q, stayed %q", first, fl.followed, a.stayed)
		}
	}
}

// F leaves a host that is gone, for the fleet of this tailnet.
func TestFLeavesAHostThatIsGone(t *testing.T) {
	fl := newFakeFleets(FleetChoice{Tailnet: "net-b"}, FleetChoice{Tailnet: "net-a", Current: true})
	a, _ := switchApp(t, fl)
	d, _ := a.desk()
	d.opening++
	turn(a, fl, "net-b")
	a.openPicker("")
	_, cmd := a.Update(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("nothing asked")
	}
	cmd()
	if !slices.Equal(fl.asked, []string{"net-b"}) {
		t.Fatalf("asked %q", fl.asked)
	}
}

// What is typed must not wait in a connection for a host that is gone.
func TestAHeldFleetsTerminalsAreCut(t *testing.T) {
	fl := newFakeFleets(FleetChoice{Tailnet: "net-a", Current: true})
	a, _ := switchApp(t, fl)
	d, _ := a.desk()
	d.Update(FrameMsg{}, &a.c)
	d.View(&a.c, 160, 40)
	tm := d.mgr.get("api", 80, 24)
	d.mgr.connect(tm, false)
	live := func() bool { st, _, _ := tm.status(); return st == termLive }
	if !waitFor(5*time.Second, live) {
		t.Fatal("never live")
	}
	turn(a, fl, "net-b")
	if !waitFor(5*time.Second, func() bool { return !live() }) {
		t.Fatal("still connected")
	}
}
