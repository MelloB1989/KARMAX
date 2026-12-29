package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A project's lead runs as a desk session. The Sessions tab marks it with
// its project, and P on it opens the project view there; L in the project
// view goes back to the lead's session.

// leadsRetry is how long a fleetd that gave no projects list is left alone.
const leadsRetry = time.Minute

// leadsMsg is fleetd's projects list, asked for the leads.
type leadsMsg struct {
	list []fleetapi.ProjectSummary
	err  error
}

// leadsOf is each project's lead session → the project, by the list's Lead.
func leadsOf(list []fleetapi.ProjectSummary) map[string]string {
	out := map[string]string{}
	for _, p := range list {
		if _, ok := out[p.Lead]; p.Lead != "" && p.ID != "" && p.State != fleetapi.ProjectClosed && !ok {
			out[p.Lead] = p.ID
		}
	}
	return out
}

// askLeads asks for the projects list as snapshots and desk changes come,
// for an admin: one at a time, no more often than the project view polls.
func (a *App) askLeads() tea.Cmd {
	if a.opts.DeskOnly || a.leadsOut || a.me().Role != fleetapi.RoleAdmin || a.c.Now.Before(a.leadsAt) {
		return nil
	}
	a.leadsOut, a.leadsAt = true, a.c.Now.Add(projectEvery)
	cl, ctx := a.opts.Client, a.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		l, err := cl.Projects(ctx)
		return leadsMsg{list: l, err: err}
	}
}

// takeLeads keeps the leads fleetd told; a failure keeps the last ones.
func (a *App) takeLeads(m leadsMsg) {
	a.leadsOut = false
	if m.err != nil {
		a.leadsAt = a.c.Now.Add(leadsRetry)
		return
	}
	scrub(m.list)
	a.c.Leads = leadsOf(m.list)
}

// desk is the Sessions tab and its place in the fleet view's tabs.
func (a *App) desk() (*deskTab, int) {
	for i, t := range a.tabs {
		if d, ok := t.(*deskTab); ok {
			return d, i
		}
	}
	return nil, -1
}

// leadHere is the project whose lead the Sessions tab is on, "" for none.
func (a *App) leadHere() string {
	d, ok := a.current().(*deskTab)
	if a.inProj || !ok {
		return ""
	}
	return a.c.Leads[d.cursorSession()]
}

// openLeadProject is P on a lead's session: the project view, on its project.
func (a *App) openLeadProject(id string) tea.Cmd {
	if a.proj.id != id {
		a.proj.choose(id, &a.c) // its fetches are start's to send
		a.otherActive = 0
	}
	return a.toggleProject()
}

// toLead is L in the project view: the Sessions tab, typing in the
// project's lead; or, in the footer, why not.
func (a *App) toLead() tea.Cmd {
	if a.proj.id == "" {
		return toast("pick a project first", false)
	}
	s, ok := a.proj.summary()
	switch {
	case !ok:
		return toast(a.proj.id+" is still loading", false)
	case s.State == fleetapi.ProjectClosed:
		return toast(s.ID+" is closed: its lead's conversation is on the Archive tab", false)
	case s.Lead == "":
		return toast(s.ID+" has no lead", true)
	}
	d, i := a.desk()
	if d == nil || !d.Visible(a.me()) {
		return toast(s.Lead+" runs on the desk, which is for admins", true)
	}
	ls, on := d.session(s.Lead)
	switch {
	case d.list == nil:
		return toast("the desk has not answered yet", true)
	case !on || !ls.Running:
		return toast("lead "+s.Lead+" is not running", true)
	}
	cmds := []tea.Cmd{a.toggleProject()}
	a.active = i
	d.goTo(s.Lead)
	return tea.Batch(append(cmds, d.Update(tea.WindowSizeMsg{Width: a.w, Height: a.h}, &a.c))...)
}
