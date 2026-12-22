package tui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Tests of the leads: the Sessions tab marks a project's lead and P there
// opens its project; L in the project view goes back to it.

// noProjects is a fleetd from before projects: the list is not there.
type noProjects struct{ *fleetapi.Fake }

func (noProjects) Projects(context.Context) ([]fleetapi.ProjectSummary, error) {
	return nil, &httpErr{code: http.StatusNotFound, msg: "404 page not found"}
}

func TestLeadsOfMatchesByTheListsLead(t *testing.T) {
	t.Parallel()
	list := []fleetapi.ProjectSummary{
		{ID: "shop", Lead: "lead-shop"},
		{ID: "docs", Lead: "boss"}, // a lead need not be named lead-<project>
		{ID: "ghost"},              // no lead (yet)
		{ID: "again", Lead: "lead-shop"},
		{ID: "", Lead: "lead-"},
	}
	leads := leadsOf(list)
	for _, c := range []struct{ session, want string }{
		{"lead-shop", "shop"},
		{"boss", "docs"},
		{"lead-ghost", ""}, // named like a lead, of no project
		{"lead-docs", ""},
		{"api", ""},
		{"", ""},
		{"lead-", ""},
	} {
		if got := leads[c.session]; got != c.want {
			t.Errorf("%q leads %q, want %q", c.session, got, c.want)
		}
	}
	if got := leadsOf(nil); len(got) != 0 {
		t.Errorf("no projects, leads %v", got)
	}
}

// leadApp is an admin's app on the fake, its desk with lead-shop and
// lead-ghost (a name like a lead's, of no project), the leads and the desk
// as the first snapshot brings them.
func leadApp(t *testing.T, projects bool) (*App, *fleetapi.Fake) {
	t.Helper()
	ctx := context.Background()
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	for _, n := range []string{"lead-shop", "lead-ghost"} {
		if _, err := f.DeskCreate(ctx, fleetapi.DeskCreate{Name: n, Dir: "/home/op/code/api"}); err != nil {
			t.Fatal(err)
		}
	}
	var cl fleetapi.Client = f
	if !projects {
		cl = noProjects{f}
	}
	a := newApp(ctx, Options{Client: cl, Version: "v0.3.0", NoAnim: true, Now: clock})
	a.Init()
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	s, err := f.Watch(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, cmd := a.Update(SnapshotMsg{Snap: s})
	got := 0
	for _, m := range runCmdFor(cmd, time.Second) {
		switch m.(type) {
		case leadsMsg, deskListMsg:
			a.Update(m)
			got++
		}
	}
	d, _ := a.desk()
	if got != 2 || d.list == nil {
		t.Fatalf("the first snapshot brought %d of the leads and the desk", got)
	}
	return a, f
}

// onSession shows the Sessions tab with its cursor on session, as ↓ does.
func onSession(t *testing.T, a *App, session string) *deskTab {
	t.Helper()
	goTab(t, a, "Sessions")
	d := a.current().(*deskTab)
	for range 12 {
		if d.cursorSession() == session {
			view(a)
			return d
		}
		press(a, "down")
	}
	t.Fatalf("the cursor never came to %s: on %q", session, d.cursorSession())
	return nil
}

// toastOf is the footer's word a command brings, "" for none.
func toastOf(cmd tea.Cmd) string {
	for _, m := range runCmd(cmd) {
		if tm, ok := m.(ToastMsg); ok {
			return tm.Text
		}
	}
	return ""
}

func TestPOnALeadsSessionOpensItsProject(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		projects bool
		session  string
		project  string // "" is P as ever: the project view, to pick one
	}{
		{"a lead", true, "lead-shop", "shop"},
		{"named like a lead, of no project", true, "lead-ghost", ""},
		{"not a lead", true, "api", ""},
		{"a fleetd without projects", false, "lead-shop", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, _ := leadApp(t, c.projects)
			if !c.projects && a.c.Leads != nil {
				t.Fatalf("a fleetd without projects gave leads %v", a.c.Leads)
			}
			d := onSession(t, a, c.session)
			v := ansi.Strip(view(a))
			if hinted := strings.Contains(v, "P project shop"); hinted != (c.project != "") {
				t.Errorf("the footer's P hint shown %v:\n%s", hinted, v)
			}
			if badged := strings.Contains(v, projBadge+"shop"); badged != c.projects {
				t.Errorf("lead-shop marked %v:\n%s", badged, v)
			}
			if strings.Contains(v, projBadge+"ghost") || !c.projects && strings.Contains(v, projBadge) {
				t.Errorf("a session that leads nothing is marked:\n%s", v)
			}
			if helped := hasKey(d.Help(), "P"); helped != (c.project != "") {
				t.Errorf("? lists P %v", helped)
			}
			_, cmd := a.Update(keyMsg("P"))
			if !a.inProj || a.proj.id != c.project {
				t.Fatalf("P: project view %v on %q, want %q", a.inProj, a.proj.id, c.project)
			}
			if c.project == "" {
				return
			}
			if a.current().Title() != "Overview" {
				t.Errorf("P opened %s, not the project's Overview", a.current().Title())
			}
			for _, m := range runCmdFor(cmd, time.Second) {
				a.Update(m)
			}
			if a.proj.detail == nil || a.proj.detail.Summary.ID != "shop" {
				t.Fatalf("P did not load shop: %+v", a.proj.detail)
			}
			shows(t, a, "project shop", "lead-shop idle")
		})
	}
}

func hasKey(bs []key.Binding, k string) bool {
	return slices.ContainsFunc(bs, func(b key.Binding) bool { return b.Help().Key == k })
}

func TestLInTheProjectViewGoesToTheLead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		project string
		prep    func(a *App)
		toast   string // "" is the jump
	}{
		{"its lead runs", "shop", nil, ""},
		{"its lead is not on the desk", "docs-site", nil, "lead lead-docs-site is not running"},
		{"its lead stopped", "shop", func(a *App) {
			d, _ := a.desk()
			for i := range d.list.Sessions {
				if d.list.Sessions[i].Name == "lead-shop" {
					d.list.Sessions[i].Running = false
				}
			}
		}, "lead lead-shop is not running"},
		{"it has no lead", "shop", func(a *App) { a.proj.detail.Summary.Lead = "" }, "shop has no lead"},
		{"no project picked", "", nil, "pick a project first"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, f := leadApp(t, true)
			onSession(t, a, "lead-shop")
			press(a, "P")
			if a.proj.id != "shop" {
				t.Fatalf("P on lead-shop opened %q", a.proj.id)
			}
			if c.project != "shop" {
				a.proj.choose(c.project, &a.c)
			}
			if c.project != "" {
				d, err := f.Project(ctx, c.project)
				if err != nil {
					t.Fatal(err)
				}
				a.Update(projDetailMsg{id: c.project, d: d})
			}
			if c.prep != nil {
				c.prep(a)
			}
			if c.project != "" {
				if hinted := hasKey(a.current().Help(), "L"); hinted != (c.toast != "shop has no lead") {
					t.Errorf("the help line lists L %v: %v", hinted, a.current().Help())
				}
			}
			_, cmd := a.Update(keyMsg("L"))
			if c.toast != "" {
				if got := toastOf(cmd); got != c.toast || !a.inProj {
					t.Fatalf("L said %q (project view %v), want %q", got, a.inProj, c.toast)
				}
				return
			}
			d, ok := a.current().(*deskTab)
			if a.inProj || !ok {
				t.Fatalf("L left the project view %v, on %s", !a.inProj, a.current().Title())
			}
			if d.focused() != "lead-shop" || d.mode != typeMode {
				t.Fatalf("L: on %q, typing %v; want lead-shop", d.focused(), d.mode == typeMode)
			}
			if v := ansi.Strip(view(a)); !strings.Contains(v, "TYPING") || !strings.Contains(v, projBadge+"lead of shop") {
				t.Errorf("the desk is not typing in the lead:\n%s", v)
			}
		})
	}
}

// The leads are asked for as snapshots come: by an admin, one at a time,
// no more often than the project view polls; a fleetd without them is left
// alone a while.
func TestLeadsAreAskedForAsSnapshotsCome(t *testing.T) {
	t.Parallel()
	missing := &httpErr{code: http.StatusNotFound, msg: "404 page not found"}
	for _, c := range []struct {
		name     string
		role     fleetapi.Role
		answered bool  // the first ask's answer came
		err      error // and failed
		since    time.Duration
		ask      bool
	}{
		{"the first snapshot's on its way", fleetapi.RoleAdmin, false, nil, time.Hour, false},
		{"soon after an answer", fleetapi.RoleAdmin, true, nil, projectEvery - time.Second, false},
		{"a poll after", fleetapi.RoleAdmin, true, nil, projectEvery, true},
		{"soon after a failure", fleetapi.RoleAdmin, true, missing, leadsRetry - time.Second, false},
		{"a while after a failure", fleetapi.RoleAdmin, true, missing, leadsRetry, true},
		{"a guest", fleetapi.RoleGuest, false, nil, time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, f := testApp(t, c.role, 120, 40, false)
			snap(t, a, f)
			if asked := a.leadsOut; asked != (c.role == fleetapi.RoleAdmin) {
				t.Fatalf("the first snapshot asked %v", asked)
			}
			if c.answered {
				a.takeLeads(leadsMsg{err: c.err})
			}
			a.c.Now = a.c.Now.Add(c.since)
			if got := a.askLeads() != nil; got != c.ask {
				t.Errorf("asked again %v, want %v", got, c.ask)
			}
		})
	}
}

// A lead that comes on the desk while the fleet is quiet is marked with the
// desk's next change, under the same limit.
func TestADeskChangeAsksForTheLeads(t *testing.T) {
	t.Parallel()
	a, f := leadApp(t, true)
	l, err := f.Desk(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	now := testNow
	a.opts.Now = func() time.Time { return now }
	if _, cmd := a.Update(deskListMsg{list: l}); slices.ContainsFunc(runCmd(cmd), isLeads) {
		t.Fatal("a desk change asked again within the project view's poll")
	}
	now = now.Add(projectEvery)
	if _, cmd := a.Update(deskListMsg{list: l}); !slices.ContainsFunc(runCmd(cmd), isLeads) {
		t.Fatal("a desk change a poll later did not ask")
	}
}

func isLeads(m tea.Msg) bool { _, ok := m.(leadsMsg); return ok }
