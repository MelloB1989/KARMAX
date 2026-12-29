package tui

import (
	"context"
	"errors"
	"net/http"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// ExtClient is the followed fleet's extensions (GET /v1/x).
type ExtClient interface {
	Extensions(ctx context.Context) ([]fleetapi.Extension, error)
	// Transport carries a screen's requests to an extension of the fleet
	// followed at that moment.
	Transport(extension string) screen.Transport
	// Install is the command that gets the fleet's own fleetctl; "" when it serves none.
	Install() string
}

const (
	extEvery = time.Minute      // a right given or taken shows after this
	extRetry = 10 * time.Second // after a failure
)

type (
	extListMsg struct {
		gen  int
		list []fleetapi.Extension
		err  error
	}
	extTickMsg struct{ gen int }
)

// fleetTabs are the fleet view's tabs, made anew: fleetctl's own, then the
// registered screens', which show while the fleet has their extension.
func (a *App) fleetTabs() []Tab {
	if a.opts.DeskOnly {
		return []Tab{newSessions()}
	}
	tabs := defaultTabs()
	a.extOf, a.extOn = map[Tab]string{}, nil
	if a.opts.Ext == nil {
		return tabs
	}
	for _, s := range a.opts.Screens {
		t := newExtTab(s, a.opts.Ext.Transport(s.Extension))
		a.extOf[t] = s.Extension
		tabs = append(tabs, t)
	}
	return tabs
}

// askExts asks the followed fleet which extensions there are for this person.
func (a *App) askExts() tea.Cmd {
	if a.opts.Ext == nil {
		return nil
	}
	cl, ctx, gen := a.opts.Ext, a.c.onFleet(), a.c.FleetGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		l, err := cl.Extensions(ctx)
		return extListMsg{gen, l, err}
	}
}

// takeExts shows and hides the extensions' tabs; a failure leaves them as they are.
func (a *App) takeExts(m extListMsg) tea.Cmd {
	wait := extEvery
	if m.err != nil {
		wait = extRetry
	}
	cmds := []tea.Cmd{tea.Tick(wait, func(time.Time) tea.Msg { return extTickMsg{m.gen} })}
	if m.err != nil && statusOf(m.err) == 0 {
		return tea.Batch(cmds...)
	}
	was := a.extOn
	a.extOn = map[string]bool{}
	for _, x := range m.list {
		a.extOn[x.Name] = true
	}
	for _, t := range a.tabs {
		if w, ok := t.(waker); ok && a.extOf[t] != "" && !was[a.extOf[t]] && a.sees(t) {
			cmds = append(cmds, w.Wake(&a.c))
		}
	}
	for _, x := range m.list {
		if key := a.c.name() + "/" + x.Name; x.Screen != "" && !a.hasScreen(x.Name) && !a.extTold[key] {
			if a.extTold == nil {
				a.extTold = map[string]bool{}
			}
			a.extTold[key] = true
			line := a.c.name() + " has a screen " + oneLine(x.Screen) + " that this fleetctl lacks"
			if in := a.opts.Ext.Install(); in != "" {
				line = a.c.name() + " has a screen " + oneLine(x.Screen) + ": get its fleetctl with " + in
			}
			cmds = append(cmds, toast(line, false))
			break // one line at a time; the next ask tells of the next
		}
	}
	return tea.Batch(cmds...)
}

func (a *App) hasScreen(extension string) bool {
	for _, s := range a.opts.Screens {
		if s.Extension == extension {
			return true
		}
	}
	return false
}

// sees says a tab shows for this caller. Somebody whose groups give them an
// extension and not the fleet itself has the extension's tabs alone.
func (a *App) sees(t Tab) bool {
	if x := a.extOf[t]; x != "" {
		return a.extOn[x] && t.Visible(a.me())
	}
	return !a.extOnly() && t.Visible(a.me())
}

// extOnly: fleetd refuses this person its fleet, and has a screen for them.
func (a *App) extOnly() bool {
	if a.c.Snap != nil || statusOf(a.err) != http.StatusForbidden || a.inProj {
		return false
	}
	for _, x := range a.extOf {
		if a.extOn[x] {
			return true
		}
	}
	return false
}

// linkErr is why there is no news from fleetd; that it refuses the fleet to
// somebody who has an extension is none.
func (a *App) linkErr() error {
	if a.extOnly() {
		return nil
	}
	return a.err
}

// statusOf is the HTTP status fleetd answered with, 0 when it did not answer.
func statusOf(err error) int {
	var s interface{ Status() int }
	if errors.As(err, &s) {
		return s.Status()
	}
	return 0
}
