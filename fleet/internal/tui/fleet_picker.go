package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// fleetPicker is F's list of the saved fleets.
type fleetPicker struct {
	rows []FleetChoice
	cur  int    // starts on the current fleet
	err  string // the last switch's failure, whole: it carries the command to run
}

// fleetSwitchedMsg is a switch asked for, ended.
type fleetSwitchedMsg struct {
	tailnet string
	err     error
}

// canSwitch: there is another fleet to switch to, and this machine may.
func (a *App) canSwitch() bool { return a.opts.Fleets != nil && len(a.opts.Fleets.List()) > 1 }

// openPicker opens the picker on the fleets saved now, with a failure to show.
func (a *App) openPicker(errText string) {
	p := &fleetPicker{rows: a.opts.Fleets.List(), err: errText}
	for i, r := range p.rows {
		if r.Current {
			p.cur = i
		}
	}
	a.picker = p
}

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
		p.cur = max(min(p.cur+1, len(p.rows)-1), 0)
	case "enter":
		if a.switching != "" || p.cur >= len(p.rows) {
			return nil
		}
		to := p.rows[p.cur]
		if to.Current {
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
