package tui

import (
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	hostbook "github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// fleetPicker is F's list of the saved fleets.
type fleetPicker struct {
	rows  []FleetChoice
	cur   int                 // starts on the current fleet
	err   string              // the last switch's failure, whole: it carries the command to run
	hosts []hostbook.HostDesk // listed instead of the fleets, where there are several
	here  string              // the live one
}

// fleetSwitchedMsg is a switch asked for, ended.
type fleetSwitchedMsg struct {
	tailnet string
	err     error
}

// canSwitch: there is another fleet to switch to, and this machine may.
func (a *App) canSwitch() bool {
	return a.c.Hosts.several() || a.opts.Fleets != nil && (a.stayed != "" || len(a.opts.Fleets.List()) > 1)
}

// openPicker opens the picker on the fleets saved now, with a failure to show.
func (a *App) openPicker(errText string) {
	if h := a.c.Hosts; h.several() {
		a.picker = &fleetPicker{hosts: h.list, here: h.here, err: errText}
		a.picker.cur = max(0, slices.IndexFunc(h.list, func(x hostbook.HostDesk) bool { return x.ID == h.here }))
		return
	}
	p := &fleetPicker{rows: a.opts.Fleets.List(), err: errText}
	for i, r := range p.rows {
		if r.Current && a.stayed == "" || r.Tailnet == a.stayed {
			p.cur = i
		}
	}
	a.picker = p
}

// setHosts takes the hosts as they are now; the cursor stays on its host.
func (p *fleetPicker) setHosts(h *deskHosts) {
	on := ""
	if p.cur < len(p.hosts) {
		on = p.hosts[p.cur].ID
	}
	p.hosts = h.list
	if i := slices.IndexFunc(p.hosts, func(x hostbook.HostDesk) bool { return x.ID == on }); i >= 0 {
		p.cur = i
	}
	p.cur = max(0, min(p.cur, len(p.hosts)-1))
}

func (p *fleetPicker) len() int { return len(p.rows) + len(p.hosts) }

func (a *App) pickerKey(k string) tea.Cmd {
	p := a.picker
	switch k {
	case "ctrl+c":
		return tea.Quit
	case "esc", "q":
		a.picker = nil
	case "up", "k":
		p.cur = max(p.cur-1, 0)
	case "down", "j":
		p.cur = max(min(p.cur+1, p.len()-1), 0)
	case "enter":
		if a.switching != "" || p.cur >= p.len() {
			return nil
		}
		if p.hosts != nil {
			to := p.hosts[p.cur]
			p.err = ""
			switch {
			case to.ID == p.here:
				a.picker = nil
			case to.State == hostbook.StateOff || to.State == hostbook.StateDenied:
				p.err = offWhy(to)
				return nil
			}
			return a.goHost(to.ID, "", true)
		}
		to := p.rows[p.cur]
		if to.Current && a.stayed == "" {
			a.picker = nil
			return toast("already on "+to.Tailnet, false)
		}
		a.switching, p.err = to.Tailnet, ""
		fl, ctx := a.opts.Fleets, a.ctx
		return func() tea.Msg { return fleetSwitchedMsg{to.Tailnet, fl.Switch(ctx, to.Tailnet)} }
	}
	return nil
}

// switched ends the pending switch; a failure shows in the picker, opened again if it was closed.
func (a *App) switched(m fleetSwitchedMsg) tea.Cmd {
	a.switching = ""
	if m.err == nil {
		a.picker = nil
		return nil
	}
	if a.picker == nil {
		a.openPicker("")
	}
	a.picker.err = m.err.Error()
	return nil
}

// view is the picker in exactly w×h cells; the error and the keys stay in sight when the rows do not fit.
func (p *fleetPicker) view(t *Theme, now time.Time, pending string, w, h int) string {
	var tail []string
	if pending != "" {
		tail = append(tail, "", paint(t.Amber, "switching to "+oneLine(pending)+"…"))
	}
	if p.err != "" {
		tail = append(tail, "")
		for l := range strings.SplitSeq(ansi.Wrap("✕ "+sanitize(p.err, false), max(w, 1), ""), "\n") {
			tail = append(tail, t.Danger.Render(l))
		}
	}
	tail = append(tail, "", t.Muted.Render("↑↓ choose · ⏎ switch · esc close"))

	if p.hosts != nil {
		return p.hostsView(t, now, tail, w, h)
	}
	cells := make([][3]string, len(p.rows))
	var wide [3]int
	for i, r := range p.rows {
		cells[i] = [3]string{oneLine(r.Tailnet), oneLine(r.Label), oneLine(r.Host)}
		for j, c := range cells[i] {
			wide[j] = max(wide[j], lipgloss.Width(c))
		}
	}
	room := max(h-2-len(tail), 1)
	from := max(0, min(p.cur-room/2, len(p.rows)-room))
	lines := []string{t.Title.Render("Fleets"), ""}
	for i := from; i < min(from+room, len(p.rows)); i++ {
		r, mark, reached := p.rows[i], " ", "never reached"
		if r.Current {
			mark = paint(t.Green, "●")
		}
		if !r.Reached.IsZero() {
			reached = "reached " + Age(now.Sub(r.Reached)) + " ago"
		}
		s := ""
		for j, c := range cells[i] {
			if wide[j] > 0 {
				s += Fit(c, wide[j]) + "  "
			}
		}
		st, point := lipgloss.NewStyle().Foreground(t.Text), "  "
		if i == p.cur {
			st, point = st.Bold(true), paint(t.Amber, "▸ ")
		}
		lines = append(lines, point+mark+" "+st.Render(s)+t.Muted.Render(reached))
	}
	return block(strings.Join(append(lines, tail...), "\n"), w, h)
}

// hostsView is view with the hosts: each one's name, state and way.
func (p *fleetPicker) hostsView(t *Theme, now time.Time, tail []string, w, h int) string {
	wide := 0
	for _, x := range p.hosts {
		wide = max(wide, lipgloss.Width(oneLine(x.Name)))
	}
	wide = min(wide, max(8, w/2))
	room := max(h-2-len(tail), 1)
	from := max(0, min(p.cur-room/2, len(p.hosts)-room))
	lines := []string{t.Title.Render("Hosts"), ""}
	for i := from; i < min(from+room, len(p.hosts)); i++ {
		x, mark := p.hosts[i], " "
		if x.ID == p.here {
			mark = paint(t.Green, "●")
		}
		st, point := lipgloss.NewStyle().Foreground(t.Text), "  "
		if i == p.cur {
			st, point = st.Bold(true), paint(t.Amber, "▸ ")
		}
		lines = append(lines, point+mark+" "+st.Render(Fit(oneLine(x.Name), wide))+"  "+t.Muted.Render(pickState(x, now)))
	}
	return block(strings.Join(append(lines, tail...), "\n"), w, h)
}

// pickState is a host's state in the picker, with the reason where there is one.
func pickState(x hostbook.HostDesk, now time.Time) string {
	s := ""
	switch x.State {
	case hostbook.StateUp:
		s = "up"
	case hostbook.StateDenied:
		s = "does not let you in"
	case hostbook.StateNeedsSwitch:
		return "needs a switch to tailnet " + oneLine(x.Tailnet)
	case hostbook.StateChecking:
		return "checking…"
	default:
		s = "off"
		if !x.Seen.IsZero() {
			s += ", seen " + Age(now.Sub(x.Seen)) + " ago"
		}
	}
	if x.Why != "" {
		s += " · " + oneLine(x.Why)
	}
	return s
}
