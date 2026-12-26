package tui

import (
	"reflect"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// extTab is an extension's screen as a tab. The screen's commands answer to
// this tab alone, shown or not.
type extTab struct {
	spec    screen.Spec
	tr      screen.Transport
	s       screen.Screen
	c       screen.Ctx
	theme   *Theme // what c.Theme was made from
	gen     int    // the FleetGen the screen was made in
	started bool
	ticking bool
}

// extMsg is a message for one extTab's screen, of the fleet it was asked in.
type extMsg struct {
	to  *extTab
	gen int
	msg tea.Msg
}

func newExtTab(s screen.Spec, tr screen.Transport) Tab { return &extTab{spec: s, tr: tr, s: s.New()} }

// ScreenTheme is t as an extension's screen knows it.
func ScreenTheme(t *Theme) *screen.Theme {
	return &screen.Theme{Dark: t.Dark, Act: t.Amber, Bad: t.Alert, OK: t.Green, Accent: t.Cyan,
		Text: t.Text, Dim: t.Dim, Line: t.Line, Ground: t.Ground}
}

func (e *extTab) Title() string       { return e.s.Title() }
func (e *extTab) Help() []key.Binding { return e.s.Help() }
func (e *extTab) Capturing() bool     { return e.s.Capturing() }

// Claims is the keys the screen takes before the app does.
func (e *extTab) Claims(k string) bool {
	cl, ok := e.s.(screen.Claimer)
	return ok && cl.Claims(k)
}

func screenMe(me fleetapi.Me) screen.Me {
	return screen.Me{Login: me.Name, Name: me.Name, Admin: me.Role == fleetapi.RoleAdmin}
}

func (e *extTab) Visible(me fleetapi.Me) bool {
	if l, ok := e.s.(screen.Limited); ok {
		return l.Visible(screenMe(me))
	}
	return true
}

// Background takes the screen's own answers while another tab is shown.
func (e *extTab) Background(msg tea.Msg) bool {
	m, ok := msg.(extMsg)
	return ok && m.to == e
}

// Wake starts the screen with the first snapshot, so that it is ready when
// it is opened.
// Wake starts the screen before it is opened, so that it is ready then.
func (e *extTab) Wake(c *Ctx) tea.Cmd { return e.begin(c) }

func (e *extTab) sync(c *Ctx) {
	if e.theme != c.Theme {
		e.theme, e.c.Theme = c.Theme, ScreenTheme(c.Theme)
	}
	if e.c.Motion == nil {
		e.c.Motion = motion.New(!c.NoAnim)
	}
	e.c.Now, e.c.Frame, e.c.NoAnim, e.c.Life, e.c.Transport = c.Now, c.Frame, c.NoAnim, c.FleetCtx, e.tr
	e.c.Motion.At(c.Now)
	if c.Snap != nil {
		e.c.Me = screenMe(c.Snap.Me)
	}
}

func (e *extTab) begin(c *Ctx) tea.Cmd {
	if e.gen != c.FleetGen { // what it knows is of another fleet
		e.gen, e.started, e.ticking = c.FleetGen, false, false
		e.s = e.spec.New()
		e.c.Motion = nil
	}
	e.sync(c)
	if e.started { // not waiting for a snapshot: some people may see only this screen
		return nil
	}
	e.started = true
	if s, ok := e.s.(screen.Starter); ok {
		return e.wrap(s.Start(&e.c))
	}
	return nil
}

func (e *extTab) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	cmds := []tea.Cmd{e.begin(c)}
	switch m := msg.(type) {
	case extMsg:
		if m.to != e || m.gen != e.gen {
			return cmds[0]
		}
		if _, ok := m.msg.(screen.FrameMsg); ok {
			e.ticking = false
		}
		msg = m.msg
	case FrameMsg:
		msg = screen.FrameMsg{}
	}
	cmds = append(cmds, e.wrap(e.s.Update(msg, &e.c)))
	// A drawing after this message may set something off: look once more.
	if _, frame := msg.(screen.FrameMsg); !e.ticking && e.c.Motion.On() && (!frame || e.c.Motion.Wait() > 0) {
		e.ticking = true
		gen := e.gen
		cmds = append(cmds, tea.Tick(max(motion.FrameEvery, e.c.Motion.Wait()), func(time.Time) tea.Msg {
			return extMsg{e, gen, screen.FrameMsg{}}
		}))
	}
	return tea.Batch(cmds...)
}

// wrap sends what cmd answers to this tab, and lets through what is for the
// program itself.
func (e *extTab) wrap(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	gen := e.gen
	return func() tea.Msg {
		switch m := cmd().(type) {
		case nil:
			return nil
		case tea.BatchMsg:
			out := make(tea.BatchMsg, len(m))
			for i, c := range m {
				out[i] = e.wrap(c)
			}
			return out
		case screen.ToastMsg:
			return ToastMsg{Text: m.Text, Err: m.Err}
		default:
			if t := reflect.TypeOf(m); strings.HasPrefix(t.PkgPath(), "charm.land/bubbletea") {
				return m
			}
			return extMsg{e, gen, m}
		}
	}
}

func (e *extTab) View(c *Ctx, w, h int) string {
	e.sync(c)
	e.c.W, e.c.H = w, h
	e.c.Motion.Draw()
	return fillBody(strings.Split(OnlySGR(e.s.View(&e.c, w, h)), "\n"), w, h)
}
