package tui

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	hostbook "github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// Tests of the desk over several hosts. Every host is a Fake with the
// demo's desk, so that the same session names are on each of them.

type fakeHosts struct {
	mu   sync.Mutex
	list []hostbook.HostDesk
	ch   chan struct{}
	cur  string
	cl   map[string]fleetapi.Client
	used []string
	err  error
}

func (f *fakeHosts) List() []hostbook.HostDesk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.list)
}

func (f *fakeHosts) Changed() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ch
}

func (f *fakeHosts) Client(id string) fleetapi.Client { return f.cl[id] }
func (f *fakeHosts) Current() string                  { return f.cur }

func (f *fakeHosts) Use(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.used = append(f.used, id)
	if f.err == nil {
	}
	return f.err
}

func (f *fakeHosts) Shown(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cur = id
}

// set changes a host's entry, and tells of it.
func (f *fakeHosts) set(id string, do func(x *hostbook.HostDesk)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.list {
		if f.list[i].ID == id {
			do(&f.list[i])
		}
	}
	close(f.ch)
	f.ch = make(chan struct{})
}

func hostDesk(id string, l *fleetapi.DeskList) hostbook.HostDesk {
	return hostbook.HostDesk{Status: hostbook.Status{Host: hostbook.Host{ID: id, Name: id, Reach: hostbook.ReachTailnet, Seen: clock()}, State: hostbook.StateUp, Scope: "full"},
		Desk: l, At: clock()}
}

// deskList is sessions "name status", all in one workspace called Main.
func deskList(ss ...string) *fleetapi.DeskList {
	l := &fleetapi.DeskList{Version: "v1", Workspaces: []fleetapi.DeskWorkspace{{ID: fleetapi.DefaultWorkspace, Name: "Main", Layout: fleetapi.LayoutTabs}}}
	for i, s := range ss {
		name, status, _ := strings.Cut(s, " ")
		x := fleetapi.DeskSession{Name: name, Dir: "/home/op/code/" + name, Command: "claude", Running: true, Order: i, Workspace: fleetapi.DefaultWorkspace, Status: status}
		if status == "shell" {
			x.Command, x.Status = fleetapi.RunShell, ""
		}
		l.Sessions = append(l.Sessions, x)
	}
	return l
}

type hostsRig struct {
	t  *testing.T
	a  *App
	h  *fakeHosts
	on map[string]*fleetapi.Fake
}

// newHostsRig is the desk alone on box-a, with box-b up and box-c off.
func newHostsRig(t *testing.T, w, h int) *hostsRig {
	t.Helper()
	r := &hostsRig{t: t, on: map[string]*fleetapi.Fake{}, h: &fakeHosts{ch: make(chan struct{}), cur: "box-a", cl: map[string]fleetapi.Client{}}}
	for _, id := range []string{"box-a", "box-b", "box-c"} {
		f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
		r.on[id], r.h.cl[id] = f, f
		l, err := f.DeskWatch(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		r.h.list = append(r.h.list, hostDesk(id, l))
	}
	r.h.list[1].Desk = deskList("import "+fleetapi.StatusWorking, "docs "+fleetapi.StatusIdle)
	r.h.list[2].Desk = deskList("batch "+fleetapi.StatusWorking, "report "+fleetapi.StatusIdle)
	r.h.list[2].State, r.h.list[2].At = hostbook.StateOff, clock().Add(-2*time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.a = newApp(ctx, Options{Client: r.h.cl["box-a"], Version: "v0.3.0", NoAnim: true, Now: clock, DeskOnly: true, Program: "fleetdesk", Hosts: r.h})
	t.Cleanup(func() { // its terminals stop with the test, so none redials into the next
		if d := r.desk(); d != nil && d.mgr != nil {
			d.mgr.close()
		}
	})
	r.a.Init()
	r.send(tea.WindowSizeMsg{Width: w, Height: h})
	if r.desk().list == nil {
		t.Fatal("the desk did not arrive")
	}
	return r
}

func (r *hostsRig) desk() *deskTab { d, _ := r.a.desk(); return d }

// send gives the app msg and what its commands make, in turn.
func (r *hostsRig) send(msg tea.Msg) {
	q, lists := []tea.Msg{msg}, map[int]int{} // the lists of each host gone to
	for i := 0; i < len(q) && i < 80; i++ {
		switch m := q[i].(type) {
		case deskPaintMsg, toastDoneMsg:
			continue
		case deskListMsg:
			if lists[m.gen]++; lists[m.gen] > 3 {
				continue // the fake answers at once, for ever
			}
		}
		_, cmd := r.a.Update(q[i])
		q = append(q, runCmdFor(cmd, 60*time.Millisecond)...)
	}
}

func (r *hostsRig) press(keys ...string) {
	for _, k := range keys {
		r.send(deskKey(k))
	}
}

func (r *hostsRig) view() string { return ansi.Strip(view(r.a)) }

// to puts the cursor on a row, by keys.
func (r *hostsRig) to(host, session string) {
	r.t.Helper()
	d := r.desk()
	for _, k := range []string{"up", "down"} {
		for range 40 {
			if x, _ := d.cursorRow(); x.host == host && x.session == session && (session != "" || x.ws == "") {
				return
			}
			r.press(k)
		}
	}
	r.t.Fatalf("no row %s/%s in\n%s", host, session, r.view())
}

func TestGoldenDeskOverThreeHosts(t *testing.T) {
	for size, s := range map[string][2]int{"120x40": {120, 40}, "80x24": {80, 24}} {
		r := newHostsRig(t, s[0], s[1])
		r.desk().toast = ToastMsg{}
		golden(t, "desk_hosts_"+size, view(r.a))
		r.press("F")
		golden(t, "desk_hosts_picker_"+size, view(r.a))
	}
}

func TestOneHostIsTheDeskAsItWas(t *testing.T) {
	draw := func(h Hosts) string {
		f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
		a := newApp(context.Background(), Options{Client: f, Version: "v0.3.0", NoAnim: true, Now: clock, Hosts: h})
		a.Init()
		a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		snap(t, a, f)
		cmd := goTab(t, a, "Sessions")
		for _, m := range runCmdFor(cmd, 60*time.Millisecond) {
			a.Update(m)
		}
		out := view(a)
		press(a, "F")
		out += view(a)
		press(a, "?")
		return out + view(a)
	}
	none := draw(nil)
	one := draw(&fakeHosts{ch: make(chan struct{}), cur: "box-a", list: []hostbook.HostDesk{hostDesk("box-a", deskList("docs "+fleetapi.StatusIdle))}})
	if none != one {
		t.Fatalf("one host changes the screen:\n%s", ansi.Strip(one))
	}
	if strings.Contains(ansi.Strip(one), "box-a") {
		t.Fatal("the one host is named")
	}
}

func TestEnterOnAnotherHostsSessionGoesThere(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk, _ = r.on["box-b"].DeskWatch(context.Background(), "") })
	r.send(hostsMsg{})
	old := r.desk()
	r.to("box-b", "notes")
	r.press("enter")
	d := r.desk()
	if d == old || r.a.c.Hosts.here != "box-b" || r.a.c.Client != r.h.cl["box-b"] || r.a.c.FleetGen != 1 {
		t.Fatalf("not on box-b: here %s, gen %d", r.a.c.Hosts.here, r.a.c.FleetGen)
	}
	if d.focused() != "notes" || d.mode != typeMode {
		t.Fatalf("in %q, mode %v", d.focused(), d.mode)
	}
	if !slices.Equal(r.h.used, []string{"box-b"}) {
		t.Fatalf("used %v", r.h.used)
	}
	eventually(t, "box-b's terminal", func() bool { return r.on["box-b"].DeskTermOf("notes") != nil })
	if r.on["box-a"].DeskTermOf("notes") != nil && !strings.Contains(r.view(), "box-b/Ops") {
		t.Fatalf("the head does not name box-b:\n%s", r.view())
	}
}

func TestALateAnswerOfTheHostLeftIsDropped(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.press("n") // box-a's form, asking for folders
	r.press("esc")
	r.send(goHostMsg{id: "box-b"})
	d := r.desk()
	before, focus := len(d.sessions()), d.focused()
	late := deskList("ghost " + fleetapi.StatusIdle)
	for _, m := range []tea.Msg{
		deskListMsg{list: late},
		deskMadeMsg{s: &late.Sessions[0]},
		deskDoneMsg{focus: "infra", active: "wops", say: "ended api"},
		deskPastedMsg{session: focus, kind: "files", paths: []string{"/home/op/x"}, names: []string{"x"}},
		dirsMsg{dirs: []string{"/home/op/box-a-only"}},
	} {
		r.a.Update(m)
		if len(d.sessions()) != before || d.focused() != focus || d.active == "wops" {
			t.Fatalf("%T of box-a landed in box-b: %d sessions, focus %q", m, len(d.sessions()), d.focused())
		}
	}
	if _, cmd := r.a.Update(deskDoneMsg{err: errors.New("api could not be ended")}); cmd == nil {
		t.Fatal("a failure on the host left is not told")
	} else if m := runCmd(cmd); !slices.ContainsFunc(m, func(m tea.Msg) bool { t, ok := m.(ToastMsg); return ok && t.Err }) {
		t.Fatalf("a failure on the host left is not told: %v", m)
	}
}

func TestAHostThatNeverAnswersHoldsUpNothing(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.State, x.Desk, x.At = hostbook.StateChecking, nil, time.Time{} })
	began := time.Now()
	r.a.Update(hostsMsg{})
	for range 20 {
		r.a.Update(deskKey("down"))
		view(r.a)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("keys took %s", d)
	}
	if v := r.view(); !strings.Contains(v, "… checking") || !strings.Contains(v, "● here") {
		t.Fatalf("\n%s", v)
	}
}

func TestTheCursorStaysOnItsSessionWhenTheListsMove(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.to("box-b", "docs")
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("new", "other", "import", "docs", "last") })
	r.send(hostsMsg{})
	if x, _ := r.desk().cursorRow(); x.session != "docs" || x.host != "box-b" {
		t.Fatalf("the cursor is on %+v", x)
	}
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("new", "other", "import", "last") })
	r.send(hostsMsg{})
	if x, _ := r.desk().cursorRow(); x.session != "" || x.host != "box-b" {
		t.Fatalf("docs is gone, and the cursor is on %+v", x)
	}
}

func TestAnOffHostIsNotGoneTo(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.to("box-c", "batch")
	r.press("enter")
	if len(r.h.used) != 0 || r.a.c.Hosts.here != "box-a" {
		t.Fatalf("went to an off host: %v", r.h.used)
	}
	if v := r.view(); !strings.Contains(v, "box-c is off, its list is from") {
		t.Fatalf("not said:\n%s", v)
	}
}

func TestOnlyThePickerSwitchesTheTailnet(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.State, x.Tailnet = hostbook.StateNeedsSwitch, "other.example.com" })
	r.send(hostsMsg{})
	r.to("box-b", "docs")
	r.press("enter")
	if len(r.h.used) != 0 {
		t.Fatal("a session's ⏎ switched the tailnet")
	}
	r.press("F", "down")
	if v := r.view(); !strings.Contains(v, "needs a switch to tailnet other.example.com") {
		t.Fatalf("\n%s", v)
	}
	r.h.err = errors.New("this machine may not switch")
	r.press("enter")
	if r.a.picker == nil || !strings.Contains(r.view(), "this machine may not switch") || r.a.c.Hosts.here != "box-a" {
		t.Fatalf("a refused switch is not shown:\n%s", r.view())
	}
	r.h.err = nil
	r.press("enter")
	if r.a.c.Hosts.here != "box-b" || r.a.picker != nil {
		t.Fatalf("on %s", r.a.c.Hosts.here)
	}
}

func TestNewsOfAnotherHostIsSaidAndGoneTo(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) {
		x.Desk = deskList("import "+fleetapi.StatusIdle, "docs "+fleetapi.StatusIdle)
	})
	r.send(hostsMsg{})
	d := r.desk()
	if len(d.notices) != 1 || d.notices[0].host != "box-b" || d.notices[0].session != "import" {
		t.Fatalf("%+v", d.notices)
	}
	if v := r.view(); !strings.Contains(v, "box-b/import finished its turn") || !strings.Contains(v, "ready") {
		t.Fatalf("\n%s", v)
	}
	r.send(hostsMsg{})
	if len(d.notices) != 1 {
		t.Fatal("told twice")
	}
	r.press("u")
	if r.a.c.Hosts.here != "box-b" {
		t.Fatalf("u stayed on %s", r.a.c.Hosts.here)
	}
	if ns := r.desk().notices; !slices.ContainsFunc(ns, func(n notice) bool { return n.host == "box-b" && n.session == "import" }) {
		t.Fatal("the notices did not come along")
	}
}

func TestAKeyOnAnotherHostsRowDoesNothingHere(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("api") }) // as on box-a
	r.send(hostsMsg{})
	r.to("box-b", "api")
	calls, focus, active := len(r.on["box-a"].Calls), r.desk().focused(), r.desk().active
	for _, k := range []string{"s", "l", "z", "m", "K", "J", "W", "]"} {
		r.press(k)
		if d := r.desk(); d.Capturing() || d.zoom || d.focused() != focus || d.active != active {
			t.Fatalf("%s opened something for box-a's session", k)
		}
	}
	for _, c := range r.calls("box-a", calls) {
		t.Errorf("box-a was asked: %s", c)
	}
}

// ---- acting on other hosts ----

// calls is what a host was asked since n, but for the terminals kept warm.
func (r *hostsRig) calls(id string, n int) []string {
	return slices.DeleteFunc(slices.Clone(r.on[id].Calls[n:]), func(c string) bool { return strings.HasPrefix(c, "desk term ") })
}

func TestEndingAnotherHostsSessionAsksThatHostAlone(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("notes", "api", "web") }) // named as box-a's
	r.send(hostsMsg{})
	r.to("box-b", "api")
	a, b := len(r.on["box-a"].Calls), len(r.on["box-b"].Calls)
	r.press("x")
	if v := r.view(); !strings.Contains(v, "End box-b/api?") {
		t.Fatalf("the question names no host:\n%s", v)
	}
	// While it asks, both lists move under it.
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("web", "zeta", "notes", "api") })
	r.h.set("box-a", func(x *hostbook.HostDesk) { x.Desk = deskList("web", "api") })
	r.send(hostsMsg{})
	r.press("y")
	if got := r.calls("box-a", a); len(got) != 0 {
		t.Errorf("box-a was asked: %v", got)
	}
	if got := r.calls("box-b", b); len(got) != 1 || !strings.Contains(got[0], "api") {
		t.Errorf("box-b was asked: %v", got)
	}
}

func TestRenamingAnotherHostsSession(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("api") })
	r.send(hostsMsg{})
	r.to("box-b", "api")
	a, b := len(r.on["box-a"].Calls), len(r.on["box-b"].Calls)
	r.press("r", "z", "enter")
	if got := r.calls("box-a", a); len(got) != 0 {
		t.Errorf("box-a was asked: %v", got)
	}
	if got := r.calls("box-b", b); len(got) != 1 || !strings.Contains(got[0], "api") {
		t.Errorf("box-b was asked: %v", got)
	}
}

func TestAnOffHostIsAskedNothing(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.to("box-c", "report")
	for _, k := range []string{"x", "r", "n"} {
		r.press(k)
		if r.desk().Capturing() {
			t.Errorf("%s asked something of an off host", k)
		}
	}
	if len(r.on["box-c"].Calls) != 0 {
		t.Errorf("box-c was asked: %v", r.on["box-c"].Calls)
	}
}

func TestSearchFindsOverAllHosts(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.press("/")
	for _, k := range "box-b" {
		r.press(string(k))
	}
	fs := r.desk().search.find(r.desk())
	if len(fs) != 2 || fs[0].row.host != "box-b" {
		t.Fatalf("by host: %+v", fs)
	}
	r.press("esc", "/")
	for _, k := range "code/docs" {
		r.press(string(k))
	}
	if v := r.view(); !strings.Contains(v, "box-b/docs") || strings.Contains(v, "box-b/import  ") {
		t.Fatalf("by folder:\n%s", v)
	}
	r.press("enter")
	if r.a.c.Hosts.here != "box-b" || r.desk().search != nil {
		t.Fatalf("on %s", r.a.c.Hosts.here)
	}
}

func TestANewSessionOnAnotherHost(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	r.h.set("box-b", func(x *hostbook.HostDesk) { x.Desk = deskList("infra " + fleetapi.StatusIdle) }) // a folder that is there
	r.send(hostsMsg{})
	r.press("n", "up")
	f := r.desk().form
	if f == nil || f.field != launchHost {
		t.Fatalf("up from the folder is not the host: %+v", f)
	}
	a := len(r.on["box-a"].Calls)
	r.press("right")
	if f.host != "box-b" || !slices.Contains(f.sugg, "/home/op/code/infra") {
		t.Fatalf("on %s, offered %v", f.host, f.sugg)
	}
	if v := r.view(); !strings.Contains(v, "◉ box-b") || strings.Contains(v, "○ box-c") {
		t.Fatalf("\n%s", v)
	}
	r.press("right") // box-c is off: it is not offered
	if f.host != "box-b" {
		t.Fatalf("an off host is chosen: %s", f.host)
	}
	r.press("tab", "enter")
	if got := r.calls("box-a", a); slices.ContainsFunc(got, func(c string) bool { return strings.Contains(c, "create") || strings.Contains(c, "new") }) {
		t.Errorf("box-a was asked: %v", got)
	}
	if r.a.c.Hosts.here != "box-b" || r.desk().focused() == "" || r.desk().mode != typeMode {
		t.Fatalf("here %s, in %q, awaits %q, box-b %v\n%s", r.a.c.Hosts.here, r.desk().focused(), r.desk().awaits, r.calls("box-b", 0), r.view())
	}
}

// ---- in fleetctl's frame ----

// watched is a fleetd that tells which snapshots were asked of it.
type watched struct {
	*fleetapi.Fake
	mu sync.Mutex
	n  int
}

func (w *watched) Watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) {
	w.mu.Lock()
	w.n++
	w.mu.Unlock()
	if since > 0 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return w.Fake.Watch(ctx, since)
}

func (w *watched) asked() int { w.mu.Lock(); defer w.mu.Unlock(); return w.n }

// newFrameRig is fleetctl's TUI on box-a, a fleetd, with box-b another one
// and box-c a host with a desk alone; all are up.
func newFrameRig(t *testing.T) (*hostsRig, map[string]*watched) {
	t.Helper()
	r, on := newHostsRig(t, 120, 40), map[string]*watched{}
	for i := range r.h.list {
		x := &r.h.list[i]
		w := &watched{Fake: r.on[x.ID]}
		on[x.ID], r.h.cl[x.ID] = w, w
		x.State, x.Has = hostbook.StateUp, map[string]bool{"GET /v1/desk": true, "GET /v1/watch": x.ID != "box-c"}
		x.Desk, _ = w.DeskWatch(context.Background(), "")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.a = newApp(ctx, Options{Client: r.h.cl["box-a"], Version: "v0.3.0", NoAnim: true, Now: clock, Hosts: r.h})
	r.send(tea.WindowSizeMsg{Width: 120, Height: 40})
	for _, m := range runCmdFor(r.a.Init(), 60*time.Millisecond) {
		r.send(m)
	}
	if r.a.c.Snap == nil {
		t.Fatal("no snapshot came")
	}
	return r, on
}

func (r *hostsRig) shown() string { return r.a.current().Title() }

func TestAHostWithoutAFleetShowsTheDeskAlone(t *testing.T) {
	r, on := newFrameRig(t)
	if all := len(r.a.visible()); all < 5 {
		t.Fatalf("a fleetd shows %d tabs", all)
	}
	r.press("F", "down", "down", "enter")
	if r.a.c.Hosts.here != "box-c" || len(r.a.visible()) != 1 || r.shown() != "Sessions" {
		t.Fatalf("on %s, %d tabs, %s", r.a.c.Hosts.here, len(r.a.visible()), r.shown())
	}
	if n := on["box-c"].asked(); n != 0 {
		t.Errorf("box-c was asked %d times for the snapshots it does not have", n)
	}
	if v := r.view(); !strings.Contains(v, "● here") || strings.Contains(v, "connecting to") {
		t.Fatalf("\n%s", v)
	}
	d := r.desk()
	r.h.set("box-c", func(x *hostbook.HostDesk) { x.Has = nil }) // its routes could not be read this time
	r.send(hostsMsg{})
	if len(r.a.visible()) != 1 || r.desk() != d {
		t.Fatal("the desk started over, though the host is the same as before")
	}
	r.to("box-b", "notes")
	r.press("enter")
	if r.a.c.Hosts.here != "box-b" || r.shown() != "Sessions" || r.desk().focused() != "notes" || len(r.a.visible()) < 5 {
		t.Fatalf("on %s, tab %s, in %q, %d tabs", r.a.c.Hosts.here, r.shown(), r.desk().focused(), len(r.a.visible()))
	}
}

// A session of another fleetd is shown at once, before that one's first snapshot.
func TestAnotherFleetdsSessionIsShownBeforeItsSnapshot(t *testing.T) {
	r, _ := newFrameRig(t)
	r.send(goHostMsg{id: "box-c"}) // from the first tab: it stays a desk alone
	r.a.Update(hostUsedMsg{id: "box-b", session: "notes", cl: r.h.cl["box-b"]})
	if r.a.c.Snap != nil || r.shown() != "Sessions" || r.desk().focused() != "notes" {
		t.Fatalf("snapshot %v, tab %s, in %q", r.a.c.Snap != nil, r.shown(), r.desk().focused())
	}
}

func TestTheTabStaysWithAChangeOfHost(t *testing.T) {
	r, _ := newFrameRig(t)
	was := r.shown()
	r.press("F", "down", "enter")
	if r.a.c.Hosts.here != "box-b" || r.shown() != was || was == "Sessions" {
		t.Fatalf("on %s, %s was shown and now %s", r.a.c.Hosts.here, was, r.shown())
	}
	if top := strings.SplitN(r.view(), "\n", 2)[0]; !strings.Contains(top, "box-b") {
		t.Fatalf("the top line does not name box-b: %s", top)
	}
}

// drawn says that no terminal of d is still on its way: each that is
// connected or connecting has its prompt on the screen.
func drawn(d *deskTab) bool {
	d.mgr.mu.Lock()
	terms := slices.Collect(maps.Values(d.mgr.terms))
	d.mgr.mu.Unlock()
	return !slices.ContainsFunc(terms, func(x *deskTerm) bool {
		st, _, _ := x.status()
		return st == termConnecting || st == termLive && !strings.Contains(x.emu.Render(), "$")
	})
}

// Every key does with one saved host what it does with none: the same
// screen, and the same asked of fleetd.
func TestEveryKeyIsTheSameWithOneHost(t *testing.T) {
	keys := []string{"up", "down", "left", "right", "enter", "esc", "tab", "/", "F", "?", "!", "[", "]", "{", "}"}
	for c := 'a'; c <= 'z'; c++ {
		keys = append(keys, string(c), strings.ToUpper(string(c)))
	}
	keys = slices.DeleteFunc(keys, func(k string) bool { return k == "q" })
	run := func(h Hosts) (views []string, calls []string) {
		f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
		a := newApp(context.Background(), Options{Client: f, Version: "v0.3.0", NoAnim: true, Now: clock, Hosts: h})
		a.Init()
		a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		snap(t, a, f)
		goTab(t, a, "Sessions")
		l, _ := f.DeskWatch(context.Background(), "")
		a.Update(deskListMsg{list: l, gen: a.c.FleetGen})
		d, _ := a.desk()
		for _, k := range keys {
			a.Update(deskKey("esc"))
			a.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl})
			a.Update(deskKey(k))
			view(a) // may connect a terminal, which draws in a moment of its own
			eventually(t, "the terminals after "+k, func() bool { return drawn(d) })
			views = append(views, view(a))
		}
		return views, slices.DeleteFunc(slices.Clone(f.Calls), func(c string) bool { return strings.HasPrefix(c, "desk term ") })
	}
	v0, c0 := run(nil)
	v1, c1 := run(&fakeHosts{ch: make(chan struct{}), cur: "box-a", list: []hostbook.HostDesk{hostDesk("box-a", deskList("docs"))}})
	for i := range v0 {
		if v0[i] != v1[i] {
			t.Errorf("after %s the screens differ:\n%s", keys[i], ansi.Strip(v1[i]))
		}
	}
	if !slices.Equal(c0, c1) {
		t.Errorf("asked %v, and with one host %v", c0, c1)
	}
}

// What is typed between the asking for a host and its coming is meant for
// neither of the two.
func TestNoKeyActsWhileTheDeskIsOnItsWay(t *testing.T) {
	for _, typing := range []bool{false, true} {
		r := newHostsRig(t, 120, 40)
		if typing {
			r.desk().goTo(r.desk().sessions()[0].Name)
		}
		r.a.Update(goHostMsg{"box-b", "docs"})
		if r.a.switching == "" || r.h.Current() != "box-a" {
			t.Fatalf("no move is under way, or box-b is current before it is shown: %q", r.h.Current())
		}
		focused, before := r.desk().focused(), [2]int{len(r.on["box-a"].Calls), len(r.on["box-b"].Calls)}
		for _, k := range []string{"s", "x", "n", "enter", "y"} {
			if _, cmd := r.a.Update(deskKey(k)); r.desk().form != nil || r.desk().focused() != focused {
				t.Errorf("typing %v: %s did something (%v)", typing, k, cmd)
			}
		}
		r.a.Update(tea.PasteMsg{Content: "ls"})
		if n := [2]int{len(r.on["box-a"].Calls), len(r.on["box-b"].Calls)}; n != before {
			t.Errorf("typing %v: the hosts were asked %v times, not %v", typing, n, before)
		}
		if _, cmd := r.a.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd == nil {
			t.Error("ctrl+c does not end the program")
		}
		r.a.Update(hostUsedMsg{id: "box-b", session: "docs", cl: r.h.cl["box-b"]})
		if r.h.Current() != "box-b" || r.a.moving() {
			t.Errorf("shown is %s", r.h.Current())
		}
	}
}

// The desk never leaves a host by itself: it says that the host is gone, once, and waits.
func TestAHostThatIsGoneIsSaidAndNotLeft(t *testing.T) {
	for _, st := range []hostbook.State{hostbook.StateNeedsSwitch, hostbook.StateOff} {
		r := newHostsRig(t, 120, 40)
		d := r.desk()
		d.goTo(d.sessions()[0].Name)
		was := d.focused()
		r.h.set("box-a", func(x *hostbook.HostDesk) { x.State = st })
		r.send(hostsMsg{})
		if r.a.c.Hosts.here != "box-a" || r.desk() != d || d.mode != typeMode || d.focused() != was {
			t.Fatalf("%s: on %s, typing %v, in %q", st, r.a.c.Hosts.here, r.desk().mode == typeMode, r.desk().focused())
		}
		if s := r.a.toast.Text; !strings.Contains(s, "box-a is ") || !strings.Contains(s, "F has the other hosts") {
			t.Errorf("%s: said %q", st, s)
		}
		n := r.a.toastN
		r.send(hostsMsg{})
		if r.a.toastN != n {
			t.Errorf("%s: said again", st)
		}
	}
}

// What is typed must not wait in a connection for a host that is gone.
func TestAHostOnAnotherTailnetHasItsTerminalsCut(t *testing.T) {
	r := newHostsRig(t, 120, 40)
	d := r.desk()
	d.goTo(d.sessions()[0].Name)
	tm := d.mgr.get(d.focused(), 80, 24)
	d.mgr.connect(tm, false)
	live := func() bool { st, _, _ := tm.status(); return st == termLive }
	if !waitFor(5*time.Second, live) {
		t.Fatal("never live")
	}
	d.mgr.mu.Lock()
	terms, before := maps.Clone(d.mgr.terms), map[string]int{}
	d.mgr.mu.Unlock()
	dial := func(x *deskTerm) (int, bool) {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.gen, x.state == termLive || x.state == termConnecting
	}
	for name, x := range terms {
		before[name], _ = dial(x)
	}
	r.h.set("box-a", func(x *hostbook.HostDesk) { x.State = hostbook.StateNeedsSwitch })
	r.a.Update(hostsMsg{})
	for name, x := range terms { // the fake takes a new connection at once: the old one has to have ended
		if !waitFor(5*time.Second, func() bool { n, on := dial(x); return n != before[name] || !on }) {
			t.Fatalf("%s is still connected", name)
		}
	}
	if r.desk() != d || d.mode != typeMode || r.a.c.Hosts.here != "box-a" {
		t.Fatal("the desk was left")
	}
}

// slowDial is a host that does not answer while a terminal is dialed.
type slowDial struct {
	fleetapi.Client
	dialing chan struct{}
}

func (s slowDial) DeskTerm(ctx context.Context, _ string, _, _ int, _ bool) (fleetapi.TermConn, error) {
	s.dialing <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAConnectionBeingMadeIsCutToo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cl := slowDial{dialing: make(chan struct{}, 8)}
	m := newTermMgr(ctx, cl)
	defer m.close()
	tm := m.get("api", 80, 24)
	m.connect(tm, false)
	<-cl.dialing
	m.cut()
	if !waitFor(5*time.Second, func() bool { st, _, _ := tm.status(); return st == termDown }) {
		t.Fatal("it is still being made")
	}
}

func TestTheHostsLineSaysTheWay(t *testing.T) {
	r := newHostsRig(t, 160, 40)
	r.h.set("box-a", func(x *hostbook.HostDesk) { x.Way = hostbook.WayLAN })
	r.h.set("box-b", func(x *hostbook.HostDesk) {
		x.Desk, _ = r.on["box-b"].DeskWatch(context.Background(), "")
		x.Way = hostbook.WayTailnet
	})
	r.send(hostsMsg{})
	v := r.view()
	if !strings.Contains(v, "● here · local network") || !strings.Contains(v, "up · Tailscale") {
		t.Fatalf("\n%s", v)
	}
}
