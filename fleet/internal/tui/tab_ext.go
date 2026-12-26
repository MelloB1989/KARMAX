package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// extTab is an extension's screen as a tab.
type extTab struct {
	s screen.Screen
	c screen.Ctx
}

func newExtTab(s screen.Spec, tr screen.Transport) Tab {
	return &extTab{s: s.New(), c: screen.Ctx{Transport: tr}}
}

func (e *extTab) Title() string            { return e.s.Title() }
func (e *extTab) Help() []key.Binding      { return e.s.Help() }
func (e *extTab) Capturing() bool          { return e.s.Capturing() }
func (e *extTab) Visible(fleetapi.Me) bool { return true }

func (e *extTab) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	e.c.Life = c.FleetCtx
	return e.s.Update(msg, &e.c)
}

func (e *extTab) View(_ *Ctx, w, h int) string { return block(e.s.View(&e.c, w, h), w, h) }
