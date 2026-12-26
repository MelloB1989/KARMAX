package tui

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type extProbe struct {
	starts int
	got    []tea.Msg
	size   [2]int
}

func (p *extProbe) Title() string       { return "Probe" }
func (p *extProbe) Help() []key.Binding { return nil }
func (p *extProbe) Capturing() bool     { return false }
func (p *extProbe) Start(c *screen.Ctx) tea.Cmd {
	p.starts++
	return c.Get("k", "route")
}
func (p *extProbe) Update(msg tea.Msg, c *screen.Ctx) tea.Cmd {
	p.got = append(p.got, msg)
	if r, ok := msg.(screen.ReplyMsg); ok && r.Key == "k" {
		return c.Toast("read", false)
	}
	return nil
}
func (p *extProbe) View(c *screen.Ctx, w, h int) string {
	p.size = [2]int{c.W, c.H}
	return "one line that is longer than the screen is"
}

type noTransport struct{}

func (noTransport) Do(context.Context, string, string, http.Header, []byte) (*http.Response, error) {
	return nil, errors.New("away")
}

// answers runs cmd and everything it batches.
func answers(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	m := cmd()
	b, ok := m.(tea.BatchMsg)
	if !ok {
		if m == nil {
			return nil
		}
		return []tea.Msg{m}
	}
	var out []tea.Msg
	for _, c := range b {
		out = append(out, answers(c)...)
	}
	return out
}

type evilProbe struct{ extProbe }

func (*evilProbe) View(*screen.Ctx, int, int) string {
	return "\x1b[1mbold\x1b[m\x1b]52;c;Zm9v\a \x1b[2Jrest\u202e"
}

func TestAnExtensionsScreenSendsTheTerminalOnlyColours(t *testing.T) {
	t.Parallel()
	e := newExtTab(screen.Spec{Name: "x", Extension: "x", New: func() screen.Screen { return &evilProbe{} }}, noTransport{})
	if got := e.View(&Ctx{Theme: NewTheme(true), FleetCtx: context.Background()}, 20, 1); strings.TrimRight(got, " ") != "\x1b[1mbold\x1b[m rest" {
		t.Errorf("%q", got)
	}
}

func TestExtTab(t *testing.T) {
	var made []*extProbe
	spec := screen.Spec{Name: "Probe", Extension: "probe", New: func() screen.Screen {
		made = append(made, &extProbe{})
		return made[len(made)-1]
	}}
	e := newExtTab(spec, noTransport{}).(*extTab)
	other := newExtTab(spec, noTransport{}).(*extTab)
	c := &Ctx{Theme: NewTheme(true), Now: time.Unix(1000, 0), NoAnim: true, FleetCtx: context.Background()}

	ms := answers(e.Wake(c)) // without a snapshot: some people may see only this
	if made[0].starts != 1 || len(ms) != 1 {
		t.Fatalf("started %d times, answers %v", made[0].starts, ms)
	}
	if !e.Background(ms[0]) || other.Background(ms[0]) {
		t.Error("an answer goes to another tab")
	}
	c.Snap = &fleetapi.Snapshot{Me: fleetapi.Me{Name: "ram", Role: fleetapi.RoleAdmin}}
	said := answers(e.Update(ms[0], c))
	if len(said) != 1 || said[0] != (ToastMsg{Text: "read"}) {
		t.Errorf("the notice became %v", said)
	}
	if e.c.Me != (screen.Me{Login: "ram", Name: "ram", Admin: true}) || made[0].starts != 1 {
		t.Errorf("me %+v, starts %d", e.c.Me, made[0].starts)
	}
	if v := e.View(c, 10, 3); len(v) == 0 || made[0].size != [2]int{10, 3} {
		t.Errorf("size %v", made[0].size)
	}

	c.FleetGen++ // another fleet: a new screen, and no late answers of the old
	n := len(made)
	answers(e.Update(ms[0], c))
	if len(made) != n+1 || made[n].starts != 1 || len(made[n].got) != 0 {
		t.Errorf("%d screens made, the new one got %v", len(made)-n, made[len(made)-1].got)
	}
}

type extFleet struct{ list []fleetapi.Extension }

func (f *extFleet) Extensions(context.Context) ([]fleetapi.Extension, error) { return f.list, nil }
func (f *extFleet) Transport(string) screen.Transport                        { return noTransport{} }
func (f *extFleet) Install() string                                          { return "" }

func (p *extProbe) Claims(k string) bool { return k == "p" }

type refusedWatch struct{}

func (refusedWatch) Error() string { return "this token may not watch the fleet" }
func (refusedWatch) Status() int   { return http.StatusForbidden }

func TestExtTabInTheApp(t *testing.T) {
	p := &extProbe{}
	f := &extFleet{}
	fake := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	a := newApp(context.Background(), Options{Client: fake, Version: "v0.3.0", NoAnim: true, Now: clock, Ext: f,
		Screens: []screen.Spec{{Name: "Probe", Extension: "probe", Key: "I", New: func() screen.Screen { return p }}}})
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	a.Update(extListMsg{gen: a.c.FleetGen})
	if strings.Contains(a.render(), "Probe") {
		t.Fatal("the tab shows although the fleet has no such extension")
	}
	// The extension is there, and the fleet itself is refused: this person may
	// see no more than the extension.
	a.Update(WatchErrMsg{Err: refusedWatch{}})
	a.Update(extListMsg{gen: a.c.FleetGen, list: []fleetapi.Extension{{Name: "probe"}}})
	if p.starts != 1 {
		t.Fatalf("started %d times", p.starts)
	}
	var tab *extTab
	for i, x := range a.tabs {
		if e, ok := x.(*extTab); ok {
			tab = e
			a.active = i
		}
	}
	a.Update(extMsg{tab, tab.gen, screen.WakeMsg{Key: "mine"}})
	a.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	var woke, key bool
	for _, m := range p.got {
		switch m := m.(type) {
		case screen.WakeMsg:
			woke = m.Key == "mine"
		case tea.KeyPressMsg:
			key = m.String() == "p"
		}
	}
	if !woke || !key {
		t.Errorf("its answer came: %v, the key it claims came: %v", woke, key)
	}
	if v := a.render(); !strings.Contains(v, "one line that is longer") {
		t.Errorf("the screen is not drawn:\n%s", v)
	}
	checkSize(t, a.render(), 100, 30)
	if v := a.render(); !strings.Contains(v, "I Probe") {
		t.Errorf("its key is not shown:\n%s", v)
	}
	snap(t, a, fake)
	a.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	if a.current() == Tab(tab) {
		t.Fatal("1 does not go to the first tab")
	}
	a.Update(tea.KeyPressMsg{Code: 'I', Text: "I", Mod: tea.ModShift})
	if a.current() != Tab(tab) {
		t.Error("I does not open the tab")
	}
}
