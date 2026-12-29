package tui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// onFleet is the context of work for the followed fleet.
func (c *Ctx) onFleet() context.Context {
	if c.FleetCtx != nil {
		return c.FleetCtx
	}
	return context.Background()
}

// waitFleet waits for the change of the fleet followed as it is called.
func (a *App) waitFleet() tea.Cmd {
	if a.opts.Fleets == nil {
		return nil
	}
	changed, ctx := a.opts.Fleets.Changed(), a.ctx
	return func() tea.Msg {
		select {
		case <-changed:
			return FleetChangedMsg{}
		case <-ctx.Done():
			return nil
		}
	}
}

// onFleet binds the tabs to the followed fleet: its name, its state files, and a
// client for it alone. waitFleet goes first, so a change in between is seen.
func (a *App) onFleet() {
	if h := a.c.Hosts; h != nil && h.moved {
		a.c.Client = a.opts.Client
		p := HostPlace{}
		if a.opts.HostPlace != nil {
			p = a.opts.HostPlace(h.here)
		}
		a.c.DeskState, a.c.FilesState, a.c.Local = p.DeskState, p.FilesState, p.Local
		if a.opts.Name != nil {
			a.c.Name = a.opts.Name()
		}
		return
	}
	if a.opts.Fleets == nil {
		return
	}
	a.c.DeskState, a.c.FilesState = a.opts.Fleets.State()
	if a.opts.Name != nil {
		a.c.Name = a.opts.Name()
	}
	if b, ok := a.opts.Client.(FleetBinder); ok {
		a.c.Client = b.OnFleet()
	}
}

// nameMsg is the name the fleet of gen answered with.
type nameMsg struct {
	gen  int
	name string
}

// refreshName asks the followed fleet for its name, the first time it is called for that fleet.
func (a *App) refreshName() tea.Cmd {
	if a.opts.RefreshName == nil || a.nameAsked == a.c.FleetGen+1 {
		return nil
	}
	a.nameAsked = a.c.FleetGen + 1
	ctx, gen, ask := a.c.FleetCtx, a.c.FleetGen, a.opts.RefreshName
	return func() tea.Msg { return nameMsg{gen, ask(ctx)} }
}

// fleetChanged starts over on the fleet followed now, and waits for the next change.
func (a *App) fleetChanged() tea.Cmd {
	wait := a.waitFleet()
	return tea.Batch(wait, a.startOver(nil))
}

// startOver ends the old fleet's work and starts every tab over on the new one.
// arrive, when it is not nil, sets up the new desk.
func (a *App) startOver(arrive func(d *deskTab) tea.Cmd) tea.Cmd {
	a.fleetStop()
	a.c.FleetCtx, a.fleetStop = context.WithCancel(a.ctx)
	a.c.FleetGen++
	stopTransfers(a.allTabs())
	if d, _ := a.desk(); d != nil && d.mgr != nil {
		d.mgr.close()
	}
	a.onFleet()
	a.c.DeskOnly = a.alone()

	a.tabs = a.fleetTabs()
	old := a.proj
	old.stop()
	a.proj = newProjState()
	a.proj.now, a.proj.termSize = a.opts.Now, old.termSize
	a.proj.gen = old.gen // an old tick must not pass for one of the new chain
	if a.inProj {
		a.active = 0
	}
	a.c.Snap, a.since, a.err, a.back = nil, 0, nil, 0
	a.c.Leads, a.leadsOut, a.leadsAt = nil, false, time.Time{}
	a.c.Selected, a.c.Working = "", &Samples{}

	if a.picker != nil {
		a.openPicker(a.picker.err)
	}

	var cmds []tea.Cmd
	if d, _ := a.desk(); d != nil && arrive != nil {
		cmds = append(cmds, arrive(d))
	}
	cmds = append(cmds, a.watch(0), a.askExts(), a.current().Update(tea.WindowSizeMsg{Width: a.w, Height: a.h}, &a.c))
	if a.inProj {
		cmds = append(cmds, a.proj.start(&a.c))
	}
	return tea.Batch(cmds...)
}

// close ends every terminal for good.
func (m *termMgr) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, t := range m.terms {
		delete(m.terms, name)
		go m.drop(t)
	}
}

// stopTransfers cancels the Files tabs' running transfers, and the queued ones before they start.
func stopTransfers(tabs []Tab) {
	for _, t := range tabs {
		ft, ok := t.(*filesTab)
		if !ok {
			continue
		}
		for _, x := range ft.xf.all() {
			if x.state.CompareAndSwap(xferQueued, xferCancelled) {
				continue
			}
			x.set(func(x *xfer) {
				if x.cancel != nil {
					x.cancel()
				}
			})
		}
	}
}

// fromOldFleet: msg answers for a fleet no longer followed.
func (a *App) fromOldFleet(msg tea.Msg) bool {
	var err error
	switch m := msg.(type) {
	case SnapshotMsg:
		return m.gen != a.c.FleetGen
	case WatchErrMsg:
		return m.gen != a.c.FleetGen
	case retryMsg:
		return m.gen != a.c.FleetGen
	case nameMsg:
		return m.gen != a.c.FleetGen
	case extListMsg:
		return m.gen != a.c.FleetGen
	case extTickMsg:
		return m.gen != a.c.FleetGen
	case deskDoneMsg:
		return m.gen != a.c.FleetGen
	case deskMadeMsg:
		return m.gen != a.c.FleetGen
	case deskPastedMsg:
		return m.gen != a.c.FleetGen
	case dirsMsg:
		return m.gen != a.c.FleetGen
	case ToastMsg:
		return m.Err && strings.Contains(m.Text, ErrFleetChanged.Error())
	case leadsMsg:
		err = m.err
	case projListMsg:
		err = m.err
	case projDetailMsg:
		err = m.err
	case projJobsMsg:
		err = m.err
	case projThreadsMsg:
		err = m.err
	case projApprovalsMsg:
		err = m.err
	case projViewsMsg:
		err = m.err
	case filesListMsg:
		err = m.err
	case filesOpMsg:
		err = m.err
	case screensMsg:
		err = m.err
	case taskMsg:
		err = m.err
	case accessMsg:
		err = m.err
	case awsMsg:
		err = m.err
	case archConvMsg:
		err = m.err
	case archReopenMsg:
		err = m.err
	}
	return errors.Is(err, ErrFleetChanged)
}
