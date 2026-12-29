package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type fakeFleets struct {
	mu          sync.Mutex
	rows        []FleetChoice
	ch          chan struct{}
	desk, files string
	asked       []string
	err         error
	hold        chan struct{} // non-nil: Switch waits for it
	held        string
	turn        chan struct{}
	followed    []string
	alone       bool
}

func newFakeFleets(rows ...FleetChoice) *fakeFleets {
	return &fakeFleets{rows: rows, ch: make(chan struct{}), turn: make(chan struct{})}
}

func (f *fakeFleets) change() {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.ch)
	f.ch = make(chan struct{})
}

func (f *fakeFleets) Changed() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ch
}

func (f *fakeFleets) State() (string, string) { return f.desk, f.files }

func (f *fakeFleets) Held() (string, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held, f.turn
}

// goTo puts this machine on another tailnet, "" back on the fleet's own.
func (f *fakeFleets) goTo(tailnet string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = tailnet
	close(f.turn)
	f.turn = make(chan struct{})
}

func (f *fakeFleets) Follow(_ context.Context, tailnet string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.followed = append(f.followed, tailnet)
}

func (f *fakeFleets) Alone() bool { return f.alone }

func (f *fakeFleets) List() []FleetChoice { return f.rows }

func (f *fakeFleets) Switch(ctx context.Context, tailnet string) error {
	f.mu.Lock()
	f.asked = append(f.asked, tailnet)
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// countingClient counts the watches, and binds as fleetctl's client does.
type countingClient struct {
	fleetapi.Client
	watches atomic.Int32
	binds   atomic.Int32
}

func (c *countingClient) Watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) {
	c.watches.Add(1)
	return c.Client.Watch(ctx, since)
}

type boundClient struct {
	fleetapi.Client
	n int32
}

func (c *countingClient) OnFleet() fleetapi.Client { return &boundClient{c.Client, c.binds.Add(1)} }

// switchApp is a 160×40 app on a Fake behind countingClient, with fl, after its first snapshot.
func switchApp(t *testing.T, fl Fleets) (*App, *countingClient) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	cc := &countingClient{Client: f}
	a := newApp(ctx, Options{Client: cc, Version: "v0.3.0", NoAnim: true, Now: clock, Fleets: fl})
	a.Init()
	a.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	snap(t, a, f)
	return a, cc
}

func TestTheAppWaitsForAFleetChange(t *testing.T) {
	fl := newFakeFleets()
	a, _ := switchApp(t, fl)
	cmd := a.waitFleet()
	fl.change()
	if msgs := runCmd(cmd); len(msgs) != 1 || msgs[0] != (FleetChangedMsg{}) {
		t.Fatalf("got %v", msgs)
	}
}

func TestAFleetChangeStartsTheTabsOver(t *testing.T) {
	fl := newFakeFleets()
	a, cc := switchApp(t, fl)
	fl.desk, fl.files = filepath.Join(t.TempDir(), "b-desk.json"), filepath.Join(t.TempDir(), "b-files.json")
	a.c.Leads, a.c.Selected, a.proj.id, a.leadsOut = map[string]string{"lead-a": "proj-a"}, "agent-01", "proj-a", true
	oldTabs, oldProj, oldCtx, oldClient := slices.Clone(a.tabs), a.proj, a.c.FleetCtx, a.c.Client
	n := cc.watches.Load()
	_, cmd := a.Update(FleetChangedMsg{})
	runCmd(cmd)
	if a.c.Leads != nil || a.c.Selected != "" || a.proj == oldProj || a.proj.id != "" || a.leadsOut {
		t.Fatal("the old fleet's leads, selection or project stayed")
	}
	for i := range a.tabs {
		if a.tabs[i] == oldTabs[i] {
			t.Errorf("tab %s kept its state", a.tabs[i].Title())
		}
	}
	if oldCtx.Err() == nil || a.c.FleetCtx.Err() != nil || a.c.FleetGen != 1 {
		t.Fatal("the old fleet's context lives on, or the new one is dead")
	}
	if a.c.DeskState != fl.desk || a.c.FilesState != fl.files {
		t.Fatalf("state files %q %q", a.c.DeskState, a.c.FilesState)
	}
	if b, ok := a.c.Client.(*boundClient); !ok || b.n != 2 || a.c.Client == oldClient {
		t.Fatalf("the tabs call through %+v", a.c.Client)
	}
	if got := cc.watches.Load() - n; got != 1 {
		t.Fatalf("%d watches started, want exactly one", got)
	}
	if a.c.Snap != nil || a.since != 0 || a.err != nil {
		t.Fatal("the old fleet's snapshot is still drawn")
	}
	if !strings.Contains(ansi.Strip(view(a)), "connecting to fleetd…") {
		t.Fatal("no wait for the new fleet")
	}
}

// In the project view, a tick of the old chain must not start a second one.
func TestAFleetChangeKeepsOneProjectChain(t *testing.T) {
	a, _ := switchApp(t, newFakeFleets())
	press(a, "P")
	old := a.proj.gen
	a.Update(FleetChangedMsg{})
	if !a.inProj || !a.proj.shown || a.proj.gen == old {
		t.Fatalf("inProj %v shown %v gen %d, was %d", a.inProj, a.proj.shown, a.proj.gen, old)
	}
}

func filesOf(t *testing.T, a *App) *filesTab {
	t.Helper()
	for _, tb := range a.tabs {
		if ft, ok := tb.(*filesTab); ok {
			return ft
		}
	}
	t.Fatal("no Files tab")
	return nil
}

func TestAFleetChangeStopsTheOldFleetsWork(t *testing.T) {
	a, _ := switchApp(t, newFakeFleets())
	d, _ := a.desk()
	d.Update(FrameMsg{}, &a.c)
	old := d.mgr.ctx
	ft := filesOf(t, a)
	running, queued := &xfer{}, &xfer{}
	ft.xf.add(running)
	ft.xf.add(queued)
	running.state.Store(xferRunning)
	cancelled := false
	running.set(func(x *xfer) { x.cancel = func() { cancelled = true } })
	a.Update(FleetChangedMsg{})
	if old.Err() == nil || !cancelled || queued.state.Load() != xferCancelled {
		t.Fatalf("terminals %v, running cancelled %v, queued %d", old.Err(), cancelled, queued.state.Load())
	}
}

func TestRepliesForTheOldFleetAreDropped(t *testing.T) {
	a, cc := switchApp(t, newFakeFleets())
	oldSnap := a.c.Snap
	a.Update(FleetChangedMsg{})
	a.Update(leadsMsg{list: []fleetapi.ProjectSummary{{ID: "proj-a", Lead: "lead-a"}}, err: fmt.Errorf("projects: %w", ErrFleetChanged)})
	if a.c.Leads != nil || !a.leadsAt.IsZero() {
		t.Fatal("the old leads")
	}
	a.Update(projListMsg{err: ErrFleetChanged})
	if a.proj.listed {
		t.Fatal("the old projects")
	}
	a.Update(ToastMsg{Text: "tasks: " + ErrFleetChanged.Error(), Err: true})
	if a.toast.Text != "" {
		t.Fatalf("toast %q", a.toast.Text)
	}
	d, _ := a.desk()
	d.Update(deskListMsg{list: &fleetapi.DeskList{Version: "v-a"}, gen: 0}, &a.c)
	if d.list != nil {
		t.Fatal("the old desk")
	}
	d.Update(deskListMsg{list: &fleetapi.DeskList{Version: "v-b"}, gen: 1}, &a.c)
	if d.list == nil || d.list.Version != "v-b" {
		t.Fatal("not the new desk")
	}
	a.Update(SnapshotMsg{Snap: oldSnap})
	if a.c.Snap != nil {
		t.Fatal("the old snapshot")
	}
	n := cc.watches.Load()
	_, cmd := a.Update(retryMsg{gen: 0})
	runCmd(cmd)
	if cc.watches.Load() != n {
		t.Fatal("the old watch chain goes on")
	}
	a.Update(xferDoneMsg{id: 1})
	if got := filesOf(t, a).xf.all(); len(got) != 0 {
		t.Fatalf("transfers %v", got)
	}
	newSnap := *oldSnap
	a.Update(SnapshotMsg{Snap: &newSnap, gen: 1})
	if a.c.Snap != &newSnap {
		t.Fatal("not the new snapshot")
	}
	for _, of := range []func(err error) tea.Msg{
		func(err error) tea.Msg { return leadsMsg{err: err} },
		func(err error) tea.Msg { return projListMsg{err: err} },
		func(err error) tea.Msg { return projDetailMsg{err: err} },
		func(err error) tea.Msg { return projJobsMsg{err: err} },
		func(err error) tea.Msg { return projThreadsMsg{err: err} },
		func(err error) tea.Msg { return projApprovalsMsg{err: err} },
		func(err error) tea.Msg { return projViewsMsg{err: err} },
		func(err error) tea.Msg { return filesListMsg{err: err} },
		func(err error) tea.Msg { return filesOpMsg{err: err} },
		func(err error) tea.Msg { return screensMsg{err: err} },
		func(err error) tea.Msg { return taskMsg{err: err} },
		func(err error) tea.Msg { return accessMsg{err: err} },
		func(err error) tea.Msg { return awsMsg{err: err} },
	} {
		if m := of(fmt.Errorf("x: %w", ErrFleetChanged)); !a.fromOldFleet(m) {
			t.Errorf("%T is taken", m)
		}
		if m := of(errors.New("x")); a.fromOldFleet(m) {
			t.Errorf("%T is dropped", m)
		}
	}
}

// deskWatchSpy's DeskWatch hands its context over and waits for it to end.
type deskWatchSpy struct {
	fleetapi.Client
	got chan context.Context
}

func (s *deskWatchSpy) DeskWatch(ctx context.Context, since string) (*fleetapi.DeskList, error) {
	s.got <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTheDeskBindsItsWorkToTheFleet(t *testing.T) {
	fc, cancel := context.WithCancel(context.Background())
	defer cancel()
	spy := &deskWatchSpy{Client: fleetapi.NewFake(fleetapi.RoleAdmin, clock), got: make(chan context.Context, 1)}
	d := newSessions().(*deskTab)
	c := &Ctx{Client: spy, Now: testNow, FleetCtx: fc, FleetGen: 3}
	done := make(chan tea.Msg, 1)
	cmd := d.poll(c)
	go func() { done <- cmd() }()
	<-spy.got
	cancel()
	select {
	case m := <-done:
		if dm := m.(deskListMsg); dm.gen != 3 || !errors.Is(dm.err, context.Canceled) {
			t.Fatalf("%+v", dm)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the desk's long poll outlived its fleet")
	}
	d.Update(FrameMsg{}, c)
	if d.mgr.ctx != context.Context(fc) {
		t.Fatal("the terminals are not bound to the fleet")
	}
}

// changedClient is a client whose fleet is gone: a terminal is refused with ErrFleetChanged.
type changedClient struct{ fleetapi.Client }

func (changedClient) DeskTerm(context.Context, string, int, int, bool) (fleetapi.TermConn, error) {
	return nil, fmt.Errorf("GET /v1/term: %w", ErrFleetChanged)
}

// goroutinesOf is the stacks of m's goroutines: the package's other tests run beside this one.
// One that has not run yet is missing, for its stack does not name m.
func goroutinesOf(m *termMgr) []string {
	b := make([]byte, 8<<20)
	b = b[:runtime.Stack(b, true)]
	var out []string
	for _, g := range strings.Split(string(b), "\n\n") {
		if strings.Contains(g, "(*termMgr)") && strings.Contains(g, fmt.Sprintf("%p", m)) {
			out = append(out, g)
		}
	}
	return out
}

func waitFor(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

func TestAFleetChangeEndsTheOldTerminals(t *testing.T) {
	a, _ := switchApp(t, newFakeFleets())
	d, _ := a.desk()
	d.Update(FrameMsg{}, &a.c)
	m := d.mgr
	m.cl = changedClient{m.cl}
	for _, n := range []string{"api", "web"} {
		tm := m.get(n, 80, 24)
		tm.mu.Lock()
		tm.want = true
		tm.mu.Unlock()
		m.connect(tm, false)
	}
	// Each terminal has a drain and a send, which end only with it: all four are seen first, or none left would prove nothing.
	if !waitFor(10*time.Second, func() bool {
		n := 0
		for _, g := range goroutinesOf(m) {
			if strings.Contains(g, "(*termMgr).drain(") || strings.Contains(g, "(*termMgr).send(") {
				n++
			}
		}
		return n == 4
	}) {
		t.Fatalf("the manager's four goroutines are not recognized:\n%s", strings.Join(goroutinesOf(m), "\n\n"))
	}
	a.Update(FleetChangedMsg{})
	if !waitFor(10*time.Second, func() bool { return len(goroutinesOf(m)) == 0 }) {
		t.Fatalf("left behind:\n%s", strings.Join(goroutinesOf(m), "\n\n"))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.terms) != 0 {
		t.Fatalf("%d terminals kept", len(m.terms))
	}
}

func TestATerminalOfAGoneFleetIsNotRetried(t *testing.T) {
	m := newTermMgr(context.Background(), changedClient{})
	tm := m.get("api", 80, 24)
	defer m.drop(tm)
	tm.mu.Lock()
	tm.want = true
	tm.mu.Unlock()
	m.connect(tm, false)
	var st termState
	if !waitFor(10*time.Second, func() bool {
		tm.mu.Lock()
		defer tm.mu.Unlock()
		st = tm.state
		return st == termIdle || st == termDown
	}) || st != termIdle {
		t.Fatalf("state %d, want idle", st)
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.retry != nil {
		t.Fatal("it is tried again")
	}
}
