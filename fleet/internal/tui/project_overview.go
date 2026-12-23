package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// projBase is what every project tab shares: the project, the picker and
// a task detail opened over the tab.
type projBase struct {
	ps   *projState
	pane *taskPane
}

func (b *projBase) Visible(fleetapi.Me) bool { return true }
func (b *projBase) Fullscreen() bool         { return b.pane != nil && b.pane.viewing() }
func (b *projBase) base() *projBase          { return b }

// Background: an open task detail's answers land while another tab is shown.
func (b *projBase) Background(msg tea.Msg) bool { return b.pane != nil && isPaneMsg(msg) }

// paneCapturing: the artifact viewer or the diff's search takes the keys.
func (b *projBase) paneCapturing() bool { return b.pane != nil && b.pane.capturing() }

// common takes the detail's messages and keys; done says the key was used.
// The shared messages are the app's to give projState, in either mode.
func (b *projBase) common(msg tea.Msg, c *Ctx) (tea.Cmd, bool) {
	k, isKey := msg.(tea.KeyPressMsg)
	if b.pane != nil {
		if isKey && k.String() == "esc" && !b.pane.capturing() {
			b.pane = nil
			return nil, true
		}
		return b.pane.update(msg, c), isKey
	}
	if isKey && b.ps.picking() {
		return b.ps.pickerKey(k.String(), c), true
	}
	return nil, false
}

// open shows plan task id's detail over the tab.
func (b *projBase) open(id string, c *Ctx) tea.Cmd {
	pt, ok := b.ps.planTask(id)
	if !ok {
		return toastCmd("no task "+id+" in "+b.ps.id, true)
	}
	p, cmd := newTaskPane(b.ps, pt, c)
	b.pane = p
	return cmd
}

// draw is the tab's body: the wait or picker, the detail, else body.
func (b *projBase) draw(c *Ctx, w, h int, body func() string) string {
	if s := b.ps.waiting(c, w, h); s != "" {
		return s
	}
	if b.pane != nil {
		return b.pane.view(c, w, h)
	}
	return body()
}

// help is the detail's keys, the picker's, or the tab's own.
func (b *projBase) help(own ...key.Binding) []key.Binding {
	switch {
	case b.pane != nil:
		return b.pane.help()
	case b.ps.picking():
		return pickerHelp
	}
	if s, ok := b.ps.summary(); ok && s.Lead != "" {
		return append(own, keyIs("L", "lead's session"))
	}
	return own
}

// ---- Overview ----

// projOverview is each milestone's progress and tasks, what is blocked or
// parked, the lead and the counts.
type projOverview struct {
	projBase
	sel, off int
}

func (o *projOverview) Title() string   { return "Overview" }
func (o *projOverview) Capturing() bool { return o.paneCapturing() }
func (o *projOverview) Help() []key.Binding {
	return o.help(keyIs("↑↓", "select"), keyIs("⏎", "open the task"), keyIs("p", "projects"), keyIs("P", "fleet view"))
}

// rows is the overview's list: each milestone, then its tasks.
func (o *projOverview) rows() (ms []*fleetapi.Milestone, ts []*fleetapi.PlanTask) {
	for _, m := range o.ps.milestones() {
		m := m
		ms = append(ms, &m)
		ts = append(ts, nil)
		for _, x := range o.ps.tasksOf(m.ID) {
			x := x
			ms = append(ms, nil)
			ts = append(ts, &x)
		}
	}
	return ms, ts
}

func (o *projOverview) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	cmd, done := o.common(msg, c)
	if done {
		return cmd
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return cmd
	}
	_, ts := o.rows()
	var tasks []int
	for i, x := range ts {
		if x != nil {
			tasks = append(tasks, i)
		}
	}
	if len(tasks) == 0 {
		return cmd
	}
	o.sel = max(0, min(o.sel, len(tasks)-1))
	switch k.String() {
	case "up", "k":
		o.sel = max(0, o.sel-1)
	case "down", "j":
		o.sel = min(len(tasks)-1, o.sel+1)
	case "home", "g":
		o.sel = 0
	case "end", "G":
		o.sel = len(tasks) - 1
	case "enter":
		return tea.Batch(cmd, o.open(ts[tasks[o.sel]].ID, c))
	}
	return cmd
}

func (o *projOverview) View(c *Ctx, w, h int) string {
	return o.draw(c, w, h, func() string { return o.body(c, w, h) })
}

func (o *projOverview) body(c *Ctx, w, h int) string {
	t := c.Theme
	wide := w >= 130
	listW, listH := w, h-1
	var side []string
	if wide {
		listW, side = w-55, o.panel(c, 52, false) // the list, " │ ", the panel
	} else {
		side = o.panel(c, w, h < 30)
		listH = h - 1 - len(side) - 1
	}
	ms, ts := o.rows()
	sum, _ := o.ps.summary()
	var lines []string
	selRow, n := 0, 0
	for i := range ms {
		switch {
		case ms[i] != nil:
			lines = append(lines, o.milestoneRow(c, *ms[i], sum, listW))
		default:
			if n == o.sel {
				selRow = len(lines)
			}
			lines = append(lines, o.taskRow(c, *ts[i], n == o.sel, listW))
			n++
		}
	}
	listH = max(1, listH)
	o.off = scrollTo(o.off, selRow, len(lines), listH)
	shown := lines[min(o.off, len(lines)):]
	out := []string{o.ps.header(c, w)}
	if wide {
		for i := 0; i < h-1; i++ {
			l, r := "", ""
			if i < len(shown) && i < listH {
				l = shown[i]
			}
			if i < len(side) {
				r = side[i]
			}
			out = append(out, Fit(l, listW)+t.Border.Render(" │ ")+r)
		}
		return fillBody(out, w, h)
	}
	out = append(out, shown[:min(len(shown), listH)]...)
	out = append(out, "")
	return fillBody(append(out, side...), w, h)
}

func (o *projOverview) milestoneRow(c *Ctx, m fleetapi.Milestone, s fleetapi.ProjectSummary, w int) string {
	t := c.Theme
	done, total := 0, 0
	for _, x := range s.Milestones {
		if x.ID == m.ID {
			done, total = x.Done, x.Total
		}
	}
	tasks := map[string]int{}
	for _, x := range o.ps.tasksOf(m.ID) {
		tasks[x.State]++
	}
	bw := 20
	if w < 90 {
		bw = 10
	}
	right := barIn(t, progressColor(t, m.State, tasks), pct(done, total), bw) + " " + t.Strong.Render(fmt.Sprintf("%d/%d", done, total)) + " " + paint(stateColor(t, m.State), Fit(m.State, 7))
	return spread(t.Title.Render(m.ID+" "+m.Title), right, w)
}

func (o *projOverview) taskRow(c *Ctx, x fleetapi.PlanTask, sel bool, w int) string {
	t := c.Theme
	mark, id := "  ", lipgloss.NewStyle().Foreground(t.Text).Render(Fit(x.ID, 13))
	if sel {
		mark, id = t.Selected.Render("▸ "), t.Selected.Render(Fit(x.ID, 13))
	}
	waits := ""
	if len(x.WaitsOn) > 0 && w >= 100 {
		waits = Fit(paint(t.Alert, "⇢ "+strings.Join(x.WaitsOn, ",")), 14) + " "
	}
	right := t.Muted.Render(Fit(cmpStr(x.Agent, "—"), 9)) + " " + waits + Fit(diffStat(t, x), 15) + " " + t.Muted.Render(fmt.Sprintf("%5s", Since(c.Now, x.Updated)))
	if w < 70 { // narrow: the title before the agent and the diff
		right = t.Muted.Render(fmt.Sprintf("%4s", Since(c.Now, x.Updated)))
	}
	left := mark + stateMark(t, x.State) + " " + id + " " + lipgloss.NewStyle().Foreground(t.Text).Render(x.Title)
	return spread(left, right, w)
}

// panel is what needs an eye: blocked and parked tasks, loops, the lead and
// the counts; short leaves out the notes and puts the lead on one line.
func (o *projOverview) panel(c *Ctx, w int, short bool) []string {
	t := c.Theme
	s, _ := o.ps.summary()
	out := []string{section(t, "Blocked and parked", w)}
	stuck := 0
	if d := o.ps.detail; d != nil {
		for _, x := range d.Tasks {
			if x.State != "blocked" && x.State != "parked" {
				continue
			}
			stuck++
			on := strings.Join(x.WaitsOn, ", ")
			line := stateMark(t, x.State) + " " + t.Strong.Render(x.ID) + t.Muted.Render(" "+x.State)
			if on != "" {
				line += t.Muted.Render(" on ") + lipgloss.NewStyle().Foreground(t.Text).Render(on)
			}
			out = append(out, Fit(line, w))
			if x.Note != "" && !short {
				out = append(out, Fit(t.Muted.Render("  "+x.Note), w))
			}
		}
		for _, l := range d.Loops {
			out = append(out, Fit(t.Danger.Render("↻ loop: ")+lipgloss.NewStyle().Foreground(t.Text).Render(strings.Join(l, " → ")), w))
		}
	}
	if stuck == 0 {
		out = append(out, t.Muted.Render("nothing waits"))
	}
	lead := paint(stateColor(t, s.LeadState), cmpStr(s.LeadState, "—"))
	if short {
		return append(out, Fit(t.Muted.Render("lead ")+lipgloss.NewStyle().Foreground(t.Text).Render(cmpStr(s.Lead, "none"))+" "+lead+t.Muted.Render(" · ")+
			count(t, s.Queue, "queued to merge")+t.Muted.Render(" · ")+count(t, s.Approvals, "approvals")+t.Muted.Render(" · ")+
			count(t, s.Jobs, "jobs")+t.Muted.Render(" + ")+count(t, s.JobsQueued, "waiting"), w))
	}
	out = append(out, section(t, "Lead", w),
		Fit(lipgloss.NewStyle().Foreground(t.Text).Render(cmpStr(s.Lead, "no lead"))+" "+lead, w),
		Fit(count(t, s.Queue, "in the merge queue")+t.Muted.Render(" · ")+count(t, s.Approvals, "approvals"), w),
		Fit(count(t, s.Jobs, "jobs running")+t.Muted.Render(" · ")+count(t, s.JobsQueued, "queued"), w))
	return out
}

// count is n in color when it is not 0, then what it counts.
func count(t *Theme, n int, what string) string {
	num := t.Muted.Render(fmt.Sprint(n))
	if n > 0 {
		num = paint(t.Amber, fmt.Sprint(n))
	}
	return num + t.Muted.Render(" "+what)
}

// ---- Board ----

// projBoard is the plan's tasks in columns by state.
type projBoard struct {
	projBase
	lane int
	card []int
}

func (b *projBoard) Title() string   { return "Board" }
func (b *projBoard) Capturing() bool { return b.paneCapturing() }
func (b *projBoard) Help() []key.Binding {
	return b.help(keyIs("←→", "column"), keyIs("↑↓", "card"), keyIs("⏎", "open the task"))
}

// lanes is each state's tasks; cancelled only when there are some.
func (b *projBoard) lanes() ([]string, [][]fleetapi.PlanTask) {
	var names []string
	var cards [][]fleetapi.PlanTask
	for _, s := range planStates {
		var in []fleetapi.PlanTask
		if d := b.ps.detail; d != nil {
			for _, x := range d.Tasks {
				if x.State == s {
					in = append(in, x)
				}
			}
		}
		if s == "cancelled" && len(in) == 0 {
			continue
		}
		names, cards = append(names, s), append(cards, in)
	}
	return names, cards
}

func (b *projBoard) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	cmd, done := b.common(msg, c)
	if done {
		return cmd
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return cmd
	}
	names, cards := b.lanes()
	if len(b.card) != len(names) {
		b.card = make([]int, len(names))
	}
	b.lane = max(0, min(b.lane, len(names)-1))
	n := len(cards[b.lane])
	switch k.String() {
	case "left", "h":
		b.lane = max(0, b.lane-1)
	case "right", "l":
		b.lane = min(len(names)-1, b.lane+1)
	case "up", "k":
		b.card[b.lane] = max(0, b.card[b.lane]-1)
	case "down", "j":
		b.card[b.lane] = max(0, min(n-1, b.card[b.lane]+1))
	case "enter":
		if i := b.card[b.lane]; i < n {
			return tea.Batch(cmd, b.open(cards[b.lane][i].ID, c))
		}
	}
	return cmd
}

func (b *projBoard) View(c *Ctx, w, h int) string {
	return b.draw(c, w, h, func() string { return b.body(c, w, h) })
}

func (b *projBoard) body(c *Ctx, w, h int) string {
	t := c.Theme
	names, cards := b.lanes()
	if len(b.card) != len(names) {
		b.card = make([]int, len(names))
	}
	b.lane = max(0, min(b.lane, len(names)-1))
	// As many lanes as fit at 16 cells or more, the selected one among them.
	fit := max(1, min(len(names), (w+1)/17))
	first := max(0, min(b.lane-fit/2, len(names)-fit))
	lw := (w+1)/fit - 1
	cols := make([][]string, fit)
	for i := range fit {
		li := first + i
		on := li == b.lane
		head := stateMark(t, names[li]) + " " + t.Strong.Render(names[li]) + t.Muted.Render(fmt.Sprintf(" %d", len(cards[li])))
		if on {
			head = stateMark(t, names[li]) + " " + t.Selected.Render(names[li]) + t.Muted.Render(fmt.Sprintf(" %d", len(cards[li])))
		}
		col := []string{Fit(head, lw), t.Border.Render(strings.Repeat("─", lw))}
		for j, x := range cards[li] {
			sel := on && j == b.card[li]
			edge := t.Border.Render("│")
			id := lipgloss.NewStyle().Foreground(t.Text).Bold(true).Render(x.ID)
			if sel {
				edge, id = t.Selected.Render("▌"), t.Selected.Render(x.ID)
			}
			sub := cmpStr(x.Agent, "unassigned")
			if len(x.WaitsOn) > 0 {
				sub = "⇢ " + strings.Join(x.WaitsOn, ",")
			}
			col = append(col, Fit(edge+id, lw), Fit(edge+t.Muted.Render(x.Title), lw), Fit(edge+t.Muted.Render(sub), lw), "")
		}
		cols[i] = col
	}
	out := []string{b.ps.header(c, w)}
	if first > 0 || first+fit < len(names) {
		out[0] = spread(b.ps.header(c, w-12), t.Muted.Render(fmt.Sprintf("◂ %d/%d ▸", b.lane+1, len(names))), w)
	}
	for y := 0; y < h-1; y++ {
		var row []string
		for i := range cols {
			l := ""
			if y < len(cols[i]) {
				l = cols[i][y]
			}
			row = append(row, Fit(l, lw))
		}
		out = append(out, strings.Join(row, " "))
	}
	return fillBody(out, w, h)
}
