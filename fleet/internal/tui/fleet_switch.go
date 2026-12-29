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
	a.stayed, a.following = "", false
	a.landed = a.landed || a.opts.Fleets != nil && a.opts.Fleets.Alone()
	return tea.Batch(wait, a.startOver(nil), a.tailnetTurned())
}

// tailnetMsg: the tailnet of this machine is another than that of the fleet
// shown, or is that one again.
type tailnetMsg struct{}

// waitTurn waits for the next one.
func (a *App) waitTurn() tea.Cmd {
	if a.opts.Fleets == nil {
		return nil
	}
	_, turned := a.opts.Fleets.Held()
	ctx := a.ctx
	return func() tea.Msg {
		select {
		case <-turned:
			return tailnetMsg{}
		case <-ctx.Done():
			return nil
		}
	}
}

// tailnetTurned decides what a change of tailnet does. With something open
// the fleet stays on the screen until the person leaves it with F; else the
// new tailnet's is followed, and no key acts until it is there.
func (a *App) tailnetTurned() tea.Cmd {
	if a.opts.Fleets == nil {
		return nil
	}
	held, _ := a.opts.Fleets.Held()
	switch {
	case held == "":
		back := a.stayed != ""
		a.stayed, a.following = "", false
		if back {
			return toast("back on the tailnet of "+a.fleetName()+": it goes on", false)
		}
		return nil
	case a.stayed != "" || a.switching != "":
		return nil
	case !a.landed && a.open(): // landed: what is open there is not the person's doing
		return a.stay(held)
	}
	a.following = true
	fl, ctx := a.opts.Fleets, a.ctx
	return func() tea.Msg { fl.Follow(ctx, held); return nil }
}

// stay keeps the fleet shown, and says once that its host is gone.
func (a *App) stay(held string) tea.Cmd {
	a.stayed = held
	if d, _ := a.desk(); d != nil && d.mgr != nil {
		d.mgr.cut()
	}
	if a.picker != nil {
		a.openPicker(a.picker.err)
	}
	return toast("the host is gone: now on tailnet "+oneLine(held)+" · only F leaves it", true)
}

// fleetName is the followed fleet as the header has it.
func (a *App) fleetName() string {
	if a.opts.Fleet == nil {
		return a.c.name()
	}
	return a.opts.Fleet()
}

// open: a session, a form, a question or the list of F is open, in any tab,
// or a session is being opened.
func (a *App) open() bool {
	if a.picker != nil || a.attached {
		return true
	}
	for _, t := range a.allTabs() {
		if t.Capturing() {
			return true
		}
		switch t := t.(type) {
		case *deskTab:
			if t.sessionOpen() {
				return true
			}
		case *archiveTab:
			if t.confirm != "" {
				return true
			}
		}
	}
	return false
}

// sessionOpen: one is typed in, being opened, or shown in a pane.
func (d *deskTab) sessionOpen() bool {
	if d.mode == typeMode || d.opening > 0 {
		return true
	}
	if d.mgr == nil || d.viewedAt.IsZero() { // warmed, and never looked at
		return false
	}
	d.mgr.mu.Lock()
	defer d.mgr.mu.Unlock()
	return len(d.mgr.terms) > 0
}

// waitsForKey: the fleet on the screen changed by itself, or is about to.
// What the person does was meant for the other one, until they press ⏎.
func (a *App) waitsForKey(msg tea.Msg) (cmd tea.Cmd, dropped bool) {
	if !a.following && !a.landed {
		return nil, false
	}
	switch m := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case m.String() == "ctrl+c":
			return tea.Quit, true
		case a.landed && m.String() == "enter":
			a.landed = false
		}
		return nil, true
	case tea.PasteMsg, tea.MouseClickMsg, tea.MouseReleaseMsg, tea.MouseWheelMsg, tea.MouseMotionMsg:
		return nil, true
	}
	return nil, false
}

// landedLine takes the last line of a frame while a key is waited for.
func (a *App) landedLine(frame string) string {
	if !a.following && !a.landed || a.booting || a.w <= 0 {
		return frame
	}
	s := "this machine is on another tailnet now: going to its fleet…"
	if a.landed {
		s = "⏎ goes on · the tailnet changed: now on " + oneLine(a.fleetName())
	}
	i := strings.LastIndexByte(frame, '\n')
	return frame[:i+1] + Fit(paint(a.c.Theme.Amber, "▲ "+s), a.w)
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
