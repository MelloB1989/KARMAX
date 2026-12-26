package tui

import (
	"context"
	"errors"
	"net/http"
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
