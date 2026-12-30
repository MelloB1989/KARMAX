package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	hostbook "github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// The desk over several hosts. One host is live: the desk tab keeps one
// client, one list and one set of terminals, and they are that host's. The
// others are lists in the sidebar. Going to one of them takes the way of a
// change of fleet, so that no late answer of the host left lands in the new one.

// Hosts is the saved hosts and what each last said. List never waits.
type Hosts interface {
	List() []hostbook.HostDesk
	Changed() <-chan struct{} // closed at the next change of List
	Client(id string) fleetapi.Client
	Current() string // the one on the screen
	// Use makes a host the one that is used; it may have to change the tailnet.
	Use(ctx context.Context, id string) error
	Shown(id string) // the screen is this host's from now on
}

// HostPlace is what of a host lies on this machine.
type HostPlace struct {
	DeskState, FilesState string // as in Options
	Local                 bool
}

type (
	// hostsMsg: what the hosts say has changed.
	hostsMsg struct{}
	// goHostMsg asks to go to a host, and to a session of it ("" for none).
	goHostMsg struct{ id, session string }
	// hostUsedMsg is the end of that: the host's client, or why not.
	hostUsedMsg struct {
		id, session string
		cl          fleetapi.Client
		err         error
	}
)

// deskHosts is what the app knows of the hosts; the tabs read it.
type deskHosts struct {
	api  Hosts
	list []hostbook.HostDesk
	here string // the live host
	// moved: the live host is no longer the one the program was started on.
	moved bool
	news  map[string]*deskNews
	// unread is the news not seen of the hosts that are not live.
	unread map[string]map[string]string
	// lone is the hosts that have a desk and no fleet, as they last said:
	// one whose routes could not be read this time is what it was.
	lone map[string]bool
	gone bool // it was said that the live host is gone
}

func newDeskHosts(api Hosts) *deskHosts {
	if api == nil {
		return nil
	}
	h := &deskHosts{api: api, here: api.Current(), news: map[string]*deskNews{}, unread: map[string]map[string]string{}, lone: map[string]bool{}}
	h.look()
	h.note(time.Time{})
	return h
}

// look takes the hosts as they are now. The live one stays, also when it
// was taken off the saved hosts meanwhile: the desk is still on it.
func (h *deskHosts) look() {
	was, known := h.find(h.here)
	h.list = h.api.List()
	if _, ok := h.find(h.here); !ok && known {
		h.list = append([]hostbook.HostDesk{was}, h.list...)
	}
	for _, x := range h.list {
		if x.Has != nil {
			h.lone[x.ID] = !x.Has["GET "+fleetapi.PathWatch]
		}
	}
}

// several: there is more than one host, so the screens name them.
func (h *deskHosts) several() bool { return h != nil && len(h.list) > 1 }

func (h *deskHosts) find(id string) (hostbook.HostDesk, bool) {
	if h != nil {
		for _, x := range h.list {
			if x.ID == id {
				return x, true
			}
		}
	}
	return hostbook.HostDesk{}, false
}

// nameOf is how a host is called on screen.
func (h *deskHosts) nameOf(id string) string {
	x, _ := h.find(id)
	return oneLine(cmpStr(x.Name, id))
}

// note takes what the hosts' lists say into account. It returns what is new
// on those that are not live: the live one's news is the desk's own to tell.
func (h *deskHosts) note(now time.Time) []notice {
	var out []notice
	for _, x := range h.list {
		if x.Desk == nil {
			continue
		}
		n := h.news[x.ID]
		first := n == nil
		if first {
			n = newDeskNews()
			h.news[x.ID] = n
		}
		fresh := n.take(x.Desk, first, now)
		if x.ID == h.here {
			continue
		}
		un := h.unread[x.ID]
		if un == nil {
			un = map[string]string{}
			h.unread[x.ID] = un
		}
		for s := range un {
			if _, ok := n.statuses[s]; !ok {
				delete(un, s)
			}
		}
		for _, f := range fresh {
			f.host = x.ID
			un[f.session] = f.kind
			out = append(out, f)
		}
	}
	return out
}

// deskNews is what was last known of each session of one desk, to tell what
// is new.
type deskNews struct {
	statuses map[string]string    // the last status
	noteAt   map[string]time.Time // the latest note taken
	hooked   map[string]bool      // its Claude Code has hooks: its notes are the news, not its status
}

func newDeskNews() *deskNews {
	return &deskNews{statuses: map[string]string{}, noteAt: map[string]time.Time{}, hooked: map[string]bool{}}
}

// take is what changed for the operator since the last list: a note from a
// session's Claude Code (its hooks), or, for one without hooks, its status
// (asking, or done working). Of a first list nothing is new.
func (k *deskNews) take(l *fleetapi.DeskList, first bool, now time.Time) []notice {
	var fresh []notice
	seen := map[string]bool{}
	for _, s := range l.Sessions {
		seen[s.Name] = true
		was, is := k.statuses[s.Name], s.Status
		k.statuses[s.Name] = is
		if s.Note != nil {
			k.hooked[s.Name] = true
			if s.Note.At.After(k.noteAt[s.Name]) {
				k.noteAt[s.Name] = s.Note.At
				if !first {
					fresh = append(fresh, notice{at: now, session: s.Name, ws: s.Workspace, kind: s.Note.Kind, text: s.Note.Text})
				}
			}
			continue
		}
		if first || was == is || k.hooked[s.Name] {
			continue
		}
		switch {
		case is == fleetapi.StatusWaiting:
			fresh = append(fresh, notice{at: now, session: s.Name, ws: s.Workspace, kind: fleetapi.NoteNeeds, text: "needs you"})
		case was == fleetapi.StatusWorking && (is == fleetapi.StatusIdle || is == fleetapi.StatusBackground):
			fresh = append(fresh, notice{at: now, session: s.Name, ws: s.Workspace, kind: fleetapi.NoteDone, text: "finished its turn"})
		}
	}
	for n := range k.statuses {
		if !seen[n] {
			delete(k.statuses, n)
			delete(k.noteAt, n)
			delete(k.hooked, n)
		}
	}
	return fresh
}

// ---- the app's part ----

// waitHosts waits for the next change of the hosts.
func (a *App) waitHosts() tea.Cmd {
	if a.c.Hosts == nil {
		return nil
	}
	changed, ctx := a.c.Hosts.api.Changed(), a.ctx
	return func() tea.Msg {
		select {
		case <-changed:
			return hostsMsg{}
		case <-ctx.Done():
			return nil
		}
	}
}

// hostsChanged takes the hosts as they are now to the desk and the picker.
func (a *App) hostsChanged() tea.Cmd {
	wait := a.waitHosts() // first, so that a change from here on is seen
	h := a.c.Hosts
	h.look()
	fresh := h.note(a.c.Now)
	if a.picker != nil && a.picker.hosts != nil {
		a.picker.setHosts(h)
	}
	cmds := []tea.Cmd{wait, h.leaves()}
	if a.alone() != a.c.DeskOnly { // the live host has just said what it is
		cmds = append(cmds, a.reopen())
	}
	if d, _ := a.desk(); d != nil {
		if x, ok := h.find(h.here); ok && x.State == hostbook.StateNeedsSwitch && d.mgr != nil {
			d.mgr.cut()
		}
		cmds = append(cmds, d.tell(fresh, &a.c), d.Update(hostsMsg{}, &a.c))
	}
	return tea.Batch(cmds...)
}

// alone: there is the desk and nothing else. A host that has no snapshots to
// watch has no fleet, so nothing else of it is asked for.
func (a *App) alone() bool {
	if a.opts.DeskOnly {
		return true
	}
	if !a.c.Hosts.several() {
		return false
	}
	return a.c.Hosts.lone[a.c.Hosts.here]
}

// reopen starts over on the same host.
func (a *App) reopen() tea.Cmd {
	old, _ := a.desk()
	session := ""
	if old != nil {
		a.c.Hosts.unread[a.c.Hosts.here] = old.unread
		if old.mode == typeMode {
			session = old.focused()
		}
	}
	return a.moveTo(old, session)
}

// moveTo starts every tab over on the live host. The tab shown stays, where
// that host has it; the desk is shown when a session is gone to.
func (a *App) moveTo(old *deskTab, session string) tea.Cmd {
	if a.inProj { // a project is the other host's
		a.inProj, a.active, a.otherActive = false, a.otherActive, 0
	}
	onDesk := session != ""
	if a.active < len(a.tabs) {
		_, is := a.tabs[a.active].(*deskTab)
		onDesk = onDesk || is
	}
	return a.startOver(func(d *deskTab) tea.Cmd {
		if _, i := a.desk(); onDesk || a.active >= len(a.tabs) {
			a.active = i
		}
		return d.arrive(old, session, &a.c)
	})
}

// leaves says once that the live host is gone. The desk stays on it all the
// same: only the person goes to another host, for they may be typing.
func (h *deskHosts) leaves() tea.Cmd {
	x, ok := h.find(h.here)
	if !ok || x.State == hostbook.StateUp {
		h.gone = false
		return nil
	}
	if h.gone || x.State != hostbook.StateNeedsSwitch && x.State != hostbook.StateOff && x.State != hostbook.StateDenied {
		return nil
	}
	h.gone = true
	why := offWhy(x)
	if x.State == hostbook.StateNeedsSwitch {
		why = h.nameOf(x.ID) + " is gone: this machine is on another tailnet now"
	}
	if h.several() {
		why += " · F has the other hosts"
	}
	return toast(why, true)
}

// moving: the person asked for another host, and it is not on the screen yet.
// What they do until then is meant for neither.
func (a *App) moving() bool { return a.switching != "" && a.c.Hosts.several() }

// goHost goes to a host, and to a session of it. sw: a change of tailnet is
// what the person asked for.
func (a *App) goHost(id, session string, sw bool) tea.Cmd {
	h := a.c.Hosts
	x, ok := h.find(id)
	switch {
	case !ok:
		return toast("that host is not saved any more", true)
	case a.switching != "":
		return toast("still going to "+a.switching, true)
	case id == h.here:
		if d, _ := a.desk(); d != nil && session != "" {
			d.goTo(session)
			return d.Update(hostsMsg{}, &a.c)
		}
		return toast("already on "+h.nameOf(id), false)
	case x.State == hostbook.StateNeedsSwitch && !sw:
		return toast(h.nameOf(id)+" is on another tailnet: F, then ⏎ on it, switches", true)
	case x.State == hostbook.StateOff || x.State == hostbook.StateDenied:
		return toast(offWhy(x), true)
	}
	a.switching = h.nameOf(id)
	api, ctx := h.api, a.ctx
	return func() tea.Msg {
		m := hostUsedMsg{id: id, session: session, err: api.Use(ctx, id)}
		if m.err == nil {
			if m.cl = api.Client(id); m.cl == nil {
				m.err = errors.New("there is no way to it any more")
			}
		}
		return m
	}
}

// offWhy is why a host cannot be gone to or acted on, and how old its list is.
func offWhy(x hostbook.HostDesk) string {
	s := oneLine(cmpStr(x.Name, x.ID)) + " is off"
	if x.State == hostbook.StateDenied {
		s = oneLine(cmpStr(x.Name, x.ID)) + " does not let you in"
	}
	if x.Why != "" {
		s += " (" + oneLine(x.Why) + ")"
	}
	if x.Desk != nil && !x.At.IsZero() {
		s += ", its list is from " + x.At.Format("15:04")
	}
	return s
}

// hostUsed starts the desk over on the host gone to.
func (a *App) hostUsed(m hostUsedMsg) tea.Cmd {
	a.switching = ""
	h := a.c.Hosts
	if m.err != nil {
		why := h.nameOf(m.id) + ": " + oneLine(m.err.Error())
		if a.picker != nil {
			a.picker.err = why
			return nil
		}
		return toast(why, true)
	}
	a.picker = nil
	old, _ := a.desk()
	if old != nil {
		h.unread[h.here] = old.unread
	}
	h.here, h.moved, h.gone = m.id, true, false
	h.api.Shown(m.id)
	a.opts.Client = m.cl
	return a.moveTo(old, m.session)
}

// arrive makes a new desk the one of the host gone to: what was known of
// it is shown until it answers itself.
func (d *deskTab) arrive(old *deskTab, session string, c *Ctx) tea.Cmd {
	h := c.Hosts
	d.loadUI(c)
	if old != nil {
		d.notices, d.termFocus, d.sidebar, d.w, d.h = old.notices, old.termFocus, old.sidebar, old.w, old.h
	}
	if un := h.unread[h.here]; un != nil {
		d.unread = un
		delete(h.unread, h.here)
	}
	if x, ok := h.find(h.here); ok && x.Desk != nil {
		l := *x.Desk // the desk changes its list at once, before the host does: never the one that is shared
		l.Sessions, l.Workspaces = slices.Clone(l.Sessions), slices.Clone(l.Workspaces)
		d.take(deskListMsg{list: &l, gen: c.FleetGen}, c)
	}
	d.settle()
	if session == "" {
		d.syncCursor()
		return nil
	}
	if _, ok := d.session(session); !ok {
		d.awaits = session // just made, or gone: its next list tells
		d.syncCursor()
		return nil
	}
	d.goTo(session)
	d.syncCursor()
	return nil
}

// ---- the desk tab's part ----

// here is the live host in the sidebar's rows, "" while there is one host only.
func (d *deskTab) here() string {
	if d.hosts.several() {
		return d.hosts.here
	}
	return ""
}

// far: the row is of a host that is not live.
func (d *deskTab) far(r sideRow) bool { return r.host != d.here() }

// cursorRow is the row the cursor is on.
func (d *deskTab) cursorRow() (sideRow, bool) {
	rows := d.rows()
	if d.cursor < 0 || d.cursor >= len(rows) {
		return sideRow{}, false
	}
	return rows[d.cursor], true
}

// deskOf is a host's list: the live one's as the desk has it.
func (d *deskTab) deskOf(x hostbook.HostDesk) *fleetapi.DeskList {
	if x.ID == d.hosts.here && d.list != nil {
		return d.list
	}
	return x.Desk
}

// hostRows is the sidebar's rows over several hosts: each host, its
// workspaces, their sessions. Where they would not all fit, the workspaces
// are left out.
func (d *deskTab) hostRows() []sideRow {
	full, short := []sideRow{}, []sideRow{}
	for _, x := range d.hosts.list {
		full, short = append(full, sideRow{host: x.ID}), append(short, sideRow{host: x.ID})
		l := d.deskOf(x)
		if l == nil {
			continue
		}
		for _, w := range l.Workspaces {
			row := sideRow{host: x.ID, ws: w.ID}
			n := len(full)
			full = append(full, row)
			for _, s := range l.Sessions {
				if s.Workspace == w.ID {
					row.session = s.Name
					full, short = append(full, row), append(short, row)
				}
			}
			if len(full) == n+1 && x.ID != d.hosts.here {
				full = full[:n] // nothing in it, and nothing to do in it from here
			}
		}
	}
	if len(full)+len(d.hosts.list)-1 > d.hostRoom() {
		return short
	}
	return full
}

// hostRoom is how many lines the sidebar has for the hosts.
func (d *deskTab) hostRoom() int { return d.h - 2 - 3 }

// reseat puts the cursor back on the row it was on: over several hosts the
// rows move whenever any host says something, and a key must never meet
// another session than the one that was under the cursor. A row that is
// gone leaves the cursor on its host.
func (d *deskTab) reseat() {
	if !d.hosts.several() {
		return
	}
	rows := d.rows()
	i := slices.Index(rows, d.at)
	if i < 0 {
		i = slices.Index(rows, sideRow{host: d.at.host})
	}
	if i < 0 {
		d.syncCursor()
		return
	}
	d.cursor = i
	d.at = rows[i]
}

// tell keeps news of the other hosts, and says it.
func (d *deskTab) tell(fresh []notice, c *Ctx) tea.Cmd {
	var cmds []tea.Cmd
	var said []string
	for _, n := range fresh {
		name := c.Hosts.nameOf(n.host) + "/" + d.noticeName(n)
		d.notices = append([]notice{n}, d.notices...)
		said = append(said, name+" "+n.text)
		cmds = append(cmds, notify("Claude · "+name, n.text))
	}
	d.notices = d.notices[:min(len(d.notices), maxNotices)]
	if len(said) > 0 {
		cmds = append(cmds, toastCmd(strings.Join(said, " · ")+" · u jumps there", false))
	}
	return tea.Batch(cmds...)
}

// sessionOf is a session of any host, as last known; host "" is the live one.
func (d *deskTab) sessionOf(host, name string) (fleetapi.DeskSession, bool) {
	if host == "" || host == d.here() {
		return d.session(name)
	}
	if x, ok := d.hosts.find(host); ok && x.Desk != nil {
		for _, s := range x.Desk.Sessions {
			if s.Name == name {
				return s, true
			}
		}
	}
	return fleetapi.DeskSession{}, false
}

func (d *deskTab) noticeName(n notice) string {
	if s, ok := d.sessionOf(n.host, n.session); ok {
		return shownName(s)
	}
	return n.session
}

// noticeWs is the name of the workspace a notice is from.
func (d *deskTab) noticeWs(n notice) string {
	if n.host == "" || n.host == d.here() {
		return d.wsName(n.ws)
	}
	if x, ok := d.hosts.find(n.host); ok && x.Desk != nil {
		for _, w := range x.Desk.Workspaces {
			if w.ID == n.ws {
				return w.Name
			}
		}
	}
	return "the workspace"
}

// connectingTo is the live host by its name where there are several.
func (d *deskTab) connectingTo() string {
	if d.hosts.several() {
		return d.hosts.nameOf(d.hosts.here)
	}
	return d.server()
}

// working: something on the desk, or on another host's, is at work.
func (d *deskTab) working() bool {
	at := func(ss []fleetapi.DeskSession) bool {
		return slices.ContainsFunc(ss, func(s fleetapi.DeskSession) bool { return s.Status == fleetapi.StatusWorking })
	}
	if at(d.sessions()) {
		return true
	}
	return d.hosts.several() && slices.ContainsFunc(d.hosts.list, func(x hostbook.HostDesk) bool {
		return x.State == hostbook.StateUp && x.Desk != nil && at(x.Desk.Sessions)
	})
}

// isUnread: the news of n was not seen yet.
func (d *deskTab) isUnread(n notice) bool {
	if n.host == "" || n.host == d.here() {
		return d.unread[n.session] != ""
	}
	return d.hosts != nil && d.hosts.unread[n.host][n.session] != ""
}

// toNotice goes to the session a notice is about, on its host.
func (d *deskTab) toNotice(n notice) tea.Cmd {
	if n.host == "" || n.host == d.here() {
		d.goTo(n.session)
		return nil
	}
	return goHostCmd(n.host, n.session)
}

func goHostCmd(id, session string) tea.Cmd {
	return func() tea.Msg { return goHostMsg{id, session} }
}

// farKey is a key while the cursor is on a row of another host: it moves,
// goes there, or is refused. done is false for a key that has nothing to do
// with the row.
func (d *deskTab) farKey(k string, r sideRow, c *Ctx) (cmd tea.Cmd, done bool) {
	switch k {
	case "x", "delete", "r":
		if r.session != "" {
			return d.farAct(k, r, c), true
		}
	case "n":
		return d.farForm(r.host, c), true
	}
	switch k {
	case "up", "k", "down", "j", "left", "h", "b", "u", "!":
		return nil, false
	case "enter", "i", "right":
		return goHostCmd(r.host, r.session), true
	case "esc":
		d.syncCursor()
		return nil, true
	case "s", "W", "N", "l", "z", "[", "]", "{", "}", "r", "m", "x", "delete", "K", "J", "shift+up", "shift+down":
		return toastCmd(d.hosts.nameOf(r.host)+" is another host: ⏎ goes there first", true), true
	}
	return nil, false
}

// farClient is the way to another host for something asked of it now. A host
// that is not up is asked nothing: what is wanted of it is never kept for later.
func (d *deskTab) farClient(id string) (fleetapi.Client, tea.Cmd) {
	x, ok := d.hosts.find(id)
	switch {
	case !ok:
		return nil, toastCmd("that host is not saved any more", true)
	case x.State == hostbook.StateNeedsSwitch:
		return nil, toastCmd(d.hosts.nameOf(id)+" is on another tailnet: F, then ⏎ on it, switches", true)
	case x.State == hostbook.StateChecking:
		return nil, toastCmd(d.hosts.nameOf(id)+" has not answered yet", true)
	case x.State != hostbook.StateUp:
		return nil, toastCmd(offWhy(x), true)
	}
	if cl := d.hosts.api.Client(id); cl != nil {
		return cl, nil
	}
	return nil, toastCmd("there is no way to "+d.hosts.nameOf(id)+" any more", true)
}

// farAct ends or renames another host's session from here. Host, client and
// session are taken now, so that no change of the lists turns it to another.
func (d *deskTab) farAct(k string, r sideRow, c *Ctx) tea.Cmd {
	s, ok := d.sessionOf(r.host, r.session)
	if !ok {
		return nil
	}
	cl, no := d.farClient(r.host)
	if no != nil {
		return no
	}
	name := d.hosts.nameOf(r.host) + "/" + shownName(s)
	if k == "r" {
		d.ask = renameOf(cl, s, name)
	} else {
		d.confirm = endOf(cl, c, s, name)
	}
	return nil
}

// farForm opens the form for a new session on another host.
func (d *deskTab) farForm(id string, c *Ctx) tea.Cmd {
	if _, no := d.farClient(id); no != nil {
		return no
	}
	d.openForm(c)
	return d.formHost(id, c)
}

// formHosts is the hosts a session can be made on now.
func (d *deskTab) formHosts() []string {
	var out []string
	for _, x := range d.hosts.list {
		if x.ID == d.hosts.here || x.State == hostbook.StateUp && x.Why == "" {
			out = append(out, x.ID)
		}
	}
	return out
}

// formHost points the form at a host: the folders offered are that one's.
func (d *deskTab) formHost(id string, c *Ctx) tea.Cmd {
	f := d.form
	f.host, f.err = id, ""
	f.recents = d.recentsOf(id)
	f.n++ // what was asked of the host before does not count
	f.dir.SetValue("")
	f.prefilled = false
	f.offerRecent()
	if len(f.recents) == 0 {
		return f.lookup(d.formClient(c), c.FleetGen)
	}
	return nil
}

// formClient is the client of the form's host, nil when there is no way to it.
func (d *deskTab) formClient(c *Ctx) fleetapi.Client {
	if d.form.host == "" || d.form.host == d.here() {
		return c.Client
	}
	return d.hosts.api.Client(d.form.host)
}

// recentsOf is the folders of a host's sessions, the newest first; of the
// live host those launched in from here too.
func (d *deskTab) recentsOf(id string) []string {
	if id == d.here() {
		return d.recents()
	}
	return recentDirs(d.sessionsOf(id), nil)
}

// sessionsOf is a host's sessions, as last known.
func (d *deskTab) sessionsOf(id string) []fleetapi.DeskSession {
	if id == "" || id == d.here() {
		return d.sessions()
	}
	if x, ok := d.hosts.find(id); ok && x.Desk != nil {
		return x.Desk.Sessions
	}
	return nil
}

// hostField is the form's line of hosts, the chosen one lit.
func (d *deskTab) hostField(th *Theme, w int) string {
	var out []string
	for _, id := range d.formHosts() {
		name := d.hosts.nameOf(id)
		switch {
		case id != d.form.host:
			out = append(out, th.Muted.Render(" ○ ")+lipgloss.NewStyle().Foreground(th.Text).Render(name+" "))
		case d.form.field == launchHost:
			out = append(out, lipgloss.NewStyle().Foreground(th.Ground).Background(th.Amber).Bold(true).Render(" ◉ "+name+" "))
		default:
			out = append(out, th.Selected.Render(" ◉ "+name+" "))
		}
	}
	// the chosen one stays in view, however many there are
	for len(out) > 1 && lipgloss.Width(strings.Join(out, "")) > w {
		if i := slices.Index(d.formHosts(), d.form.host); i > 0 && len(out) > len(d.formHosts())-i {
			out = out[1:]
		} else {
			out = out[:len(out)-1]
		}
	}
	return Fit(strings.Join(out, ""), w)
}

// ---- drawing ----

// wayOf is the way a host on a tailnet answered, for its line: "local network" or "Tailscale".
func wayOf(x hostbook.HostDesk) string {
	if x.Way == "" {
		return ""
	}
	return " · " + x.Way
}

// hostState is the right end of a host's line.
func (d *deskTab) hostState(c *Ctx, x hostbook.HostDesk) (string, color.Color) {
	th := c.Theme
	if x.ID == d.hosts.here {
		if d.err != "" {
			return "○ no answer", th.Alert
		}
		return "● here" + wayOf(x), th.Green
	}
	switch x.State {
	case hostbook.StateUp:
		if x.Why != "" {
			return "○ no desk", th.Dim
		}
		n := 0
		if x.Desk != nil {
			for _, s := range x.Desk.Sessions {
				if s.Running {
					n++
				}
			}
		}
		return fmt.Sprintf("● %d up", n) + wayOf(x), th.Green
	case hostbook.StateDenied:
		return "✕ denied", th.Alert
	case hostbook.StateNeedsSwitch:
		return "○ needs a switch", th.Dim
	case hostbook.StateChecking:
		return "… checking", th.Dim
	}
	at := x.At
	if at.IsZero() {
		at = x.Seen
	}
	if at.IsZero() {
		return "○ off", th.Dim
	}
	return "○ off " + ageUnit(c.Now.Sub(at)) + " ago", th.Dim
}

// ageUnit is Age in its largest unit alone.
func ageUnit(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return Age(d.Truncate(time.Hour))
	}
	return Age(d)
}

// stateWord is a session's state in a word.
func stateWord(s fleetapi.DeskSession, unread string) string {
	switch {
	case !s.Running:
		return "ended"
	case needs(s) != "":
		return "asks you"
	case s.Status == fleetapi.StatusWorking:
		return "working"
	case unread != "":
		return "ready"
	case s.Status == fleetapi.StatusBackground:
		return "background"
	case runNote(s) == "shell":
		return "shell"
	}
	return "idle"
}

// drawHosts is the sidebar over several hosts: a line for each, its
// sessions below. Of a host that is off it is grey, and says how old it is.
func (d *deskTab) drawHosts(c *Ctx, put func(x, y, w int, s string), side box, limit int) {
	th, pal := c.Theme, paletteOf(c.Theme)
	cw := side.w - 1
	rows := d.rows()
	blank := len(rows) > 0 && len(rows)+len(d.hosts.list)-1 <= limit-2
	// The lines, and the row each is of; -1 for none.
	type drawn struct {
		s   string
		row int
	}
	var lines []drawn
	at := 0
	var x hostbook.HostDesk
	var l *fleetapi.DeskList
	for i, r := range rows {
		cur := d.mode == navMode && i == d.cursor
		mark, bg := "  ", color.Color(nil)
		if cur {
			mark, bg = "▸ ", pal.rowSel
		}
		if r.ws == "" && r.session == "" {
			if x, _ = d.hosts.find(r.host); blank && i > 0 {
				lines = append(lines, drawn{"", -1})
			}
			l = d.deskOf(x)
			if !cur {
				mark = "▾ "
			}
		}
		live := x.ID == d.hosts.here
		grey := !live && x.State != hostbook.StateUp
		fg := th.Text
		if grey {
			fg = th.Dim
		}
		var left []seg
		word, wordFg := "", th.Dim
		switch {
		case r.session != "":
			s, _ := d.sessionOf(r.host, r.session)
			unread := d.unread[s.Name]
			if !live {
				unread = d.hosts.unread[x.ID][s.Name]
			}
			glyph, glyphFg := statusGlyph(s, c.Frame), glyphColor(th, pal, s, false)
			word = stateWord(s, unread)
			if word == "asks you" || word == "ready" {
				wordFg = th.Amber
			}
			if grey {
				glyph, glyphFg, word, wordFg = "·", th.Dim, "", th.Dim
				if !x.At.IsZero() {
					word = "as of " + x.At.Format("15:04")
				}
			}
			left = []seg{{s: " " + mark, fg: th.Amber}, {s: glyph + " ", fg: glyphFg},
				{s: leadFit(s, shownName(s), cw-lipgloss.Width(word)-7), fg: fg, bold: live && s.Name == d.focused()}}
		case r.ws != "":
			n := 0
			for _, s := range l.Sessions {
				if s.Workspace == r.ws {
					n++
				}
			}
			name := r.ws
			for _, w := range l.Workspaces {
				if w.ID == r.ws {
					name = w.Name
				}
			}
			word = fmt.Sprint(n)
			left = []seg{{s: mark, fg: th.Amber}, {s: oneLine(name), fg: th.Dim, bold: live && r.ws == d.active}}
		default:
			word, wordFg = d.hostState(c, x)
			left = []seg{{s: mark, fg: th.Dim}, {s: d.hosts.nameOf(x.ID), fg: fg, bold: true}}
		}
		if i == d.cursor {
			at = len(lines)
		}
		ww := lipgloss.Width(word)
		lines = append(lines, drawn{line(max(0, cw-ww-1), bg, left...) + line(ww+1, bg, seg{s: " " + word, fg: wordFg}), i})
	}
	room := limit - 2
	top := keepInView(0, at, len(lines), room)
	for i := top; i < len(lines) && i < top+room; i++ {
		y := 2 + i - top
		put(side.x, y, cw, lines[i].s)
		if lines[i].row >= 0 {
			r := rows[lines[i].row]
			d.hits = append(d.hits, hit{b: box{side.x, y, side.w, 1}, host: r.host, ws: r.ws, session: r.session})
		}
	}
}

// hostClick is a click on a row of the sidebar over several hosts.
func (d *deskTab) hostClick(h hit) tea.Cmd {
	r := sideRow{host: h.host, ws: h.ws, session: h.session}
	if i := slices.Index(d.rows(), r); i >= 0 {
		d.cursor, d.at = i, r
	}
	if d.far(r) && r.session != "" {
		return goHostCmd(r.host, r.session)
	}
	if r.session == "" {
		d.mode = navMode
		if !d.far(r) && r.ws != "" {
			d.active, d.zoom = r.ws, false
			d.saveUI()
		}
		return nil
	}
	d.goTo(r.session)
	return nil
}

// hostsFoot says who this host takes you for, and which hosts are off.
func (d *deskTab) hostsFoot() []string {
	x, _ := d.hosts.find(d.hosts.here)
	who := d.hosts.nameOf(d.hosts.here)
	switch x.Scope {
	case "":
	case "full":
		who += " · full rights"
	default:
		who += " · " + oneLine(x.Scope)
	}
	out := []string{who}
	for _, o := range d.hosts.list {
		if o.ID != d.hosts.here && o.State == hostbook.StateOff {
			if o.Desk != nil && !o.At.IsZero() {
				out = append(out, d.hosts.nameOf(o.ID)+" is off, its list is from "+o.At.Format("15:04"))
			} else {
				out = append(out, d.hosts.nameOf(o.ID)+" is off")
			}
		}
	}
	return out
}
