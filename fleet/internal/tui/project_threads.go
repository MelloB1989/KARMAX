package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// projThreads is the messages between the project's agents, by thread,
// newest thread first; / filters by agent:, task:, kind: or text.
type projThreads struct {
	projBase
	top       int
	filter    string
	filtering bool
}

func (v *projThreads) Title() string   { return "Threads" }
func (v *projThreads) Capturing() bool { return v.filtering || v.paneCapturing() }
func (v *projThreads) Help() []key.Binding {
	if v.filtering {
		return []key.Binding{keyIs("⏎", "keep"), keyIs("esc", "clear")}
	}
	return v.help(keyIs("↑↓", "scroll"), keyIs("/", "filter agent: task: kind:"))
}

func (v *projThreads) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	cmd, done := v.common(msg, c)
	if done {
		return cmd
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return cmd
	}
	if v.filtering {
		switch k.String() {
		case "enter":
			v.filtering = false
		case "esc":
			v.filtering, v.filter = false, ""
		case "backspace":
			if r := []rune(v.filter); len(r) > 0 {
				v.filter = string(r[:len(r)-1])
			}
		default:
			if k.Text != "" {
				v.filter += k.Text
			}
		}
		v.top = 0
		return cmd
	}
	switch k.String() {
	case "/":
		v.filtering = true
	case "esc":
		v.filter = ""
	case "up", "k":
		v.top = max(0, v.top-1)
	case "down", "j":
		v.top++
	case "pgup":
		v.top = max(0, v.top-10)
	case "pgdown", "space":
		v.top += 10
	case "home", "g":
		v.top = 0
	}
	return cmd
}

// planID is the plan task a fleet task is on, else the fleet task.
func (v *projThreads) planID(task string) string {
	if pt, ok := v.ps.planTask(task); ok {
		return pt.ID
	}
	return task
}

// matches: every word of the filter matches m.
func (v *projThreads) matches(m fleetapi.ThreadMessage) bool {
	for _, w := range strings.Fields(strings.ToLower(v.filter)) {
		k, val, tagged := strings.Cut(w, ":")
		has := func(ss ...string) bool {
			for _, s := range ss {
				if strings.Contains(strings.ToLower(s), val) {
					return true
				}
			}
			return false
		}
		switch {
		case tagged && k == "agent":
			if !has(m.From, m.To) {
				return false
			}
		case tagged && k == "task":
			if !has(m.FromTask, m.ToTask, v.planID(m.FromTask), v.planID(m.ToTask)) {
				return false
			}
		case tagged && k == "kind":
			if strings.ToLower(m.Kind) != val {
				return false
			}
		default:
			val = w
			if !has(m.Text, m.From, m.To) {
				return false
			}
		}
	}
	return true
}

func (v *projThreads) View(c *Ctx, w, h int) string {
	return v.draw(c, w, h, func() string { return v.body(c, w, h) })
}

func (v *projThreads) body(c *Ctx, w, h int) string {
	t := c.Theme
	groups := map[int64][]fleetapi.ThreadMessage{}
	var order []int64
	for _, m := range v.ps.threads {
		if !v.matches(m) {
			continue
		}
		th := m.Thread
		if th == 0 {
			th = m.ID
		}
		if _, ok := groups[th]; !ok {
			order = append(order, th)
		}
		groups[th] = append(groups[th], m)
	}
	last := func(id int64) int64 { g := groups[id]; return g[len(g)-1].ID }
	slices.SortFunc(order, func(a, b int64) int { return int(last(b) - last(a)) })

	var lines []string
	for _, id := range order {
		g := groups[id]
		first, end := g[0], g[len(g)-1]
		who := first.From + " ⇄ " + first.To
		tasks := v.planID(first.FromTask) + " ⇄ " + v.planID(first.ToTask)
		head := t.Title.Render(fmt.Sprintf("#%d ", id)) + lipgloss.NewStyle().Foreground(t.Text).Render(who) + t.Muted.Render(" · "+tasks)
		meta := t.Muted.Render(fmt.Sprintf("%d · %s ago", len(g), Since(c.Now, end.Sent)))
		lines = append(lines, spread(head, meta, w))
		for _, m := range g {
			from := len(lines)
			h := threadHead(t, m.Sent, m.From, m.To, m.Kind, !m.Delivered.IsZero(), !m.Read.IsZero())
			times := "sent " + m.Sent.Local().Format("15:04")
			if !m.Delivered.IsZero() {
				times += " · delivered " + m.Delivered.Local().Format("15:04")
			}
			if !m.Read.IsZero() {
				times += " · read " + m.Read.Local().Format("15:04")
			}
			if m.Held {
				times += " · held"
			}
			if w >= 100 {
				lines = append(lines, spread("  "+h, t.Muted.Render(times), w))
			} else {
				lines = append(lines, "  "+h)
			}
			lines = append(lines, indent(wrapped(m.Text, w-6, lipgloss.NewStyle().Foreground(t.Text)), "      ")...)
			if m.Error != "" {
				lines = append(lines, "      "+t.Danger.Render(m.Error))
			}
			for i := from; i < len(lines); i++ {
				lines[i] = arriving(c, fmt.Sprintf("msg/%d", m.ID), lines[i], w)
			}
		}
		lines = append(lines, "")
	}
	out := []string{v.ps.header(c, w)}
	switch {
	case v.filtering || v.filter != "":
		cursor := ""
		if v.filtering {
			cursor = t.Selected.Render("▏")
		}
		out = append(out, t.Selected.Render("/ ")+lipgloss.NewStyle().Foreground(t.Text).Render(v.filter)+cursor+t.Muted.Render(fmt.Sprintf("   %d threads", len(order))))
	default:
		out = append(out, t.Muted.Render(fmt.Sprintf("%d threads · %d messages · / filters", len(order), len(v.ps.threads))))
	}
	if len(lines) == 0 {
		msg := "No messages between agents yet."
		if v.filter != "" {
			msg = "Nothing matches the filter."
		}
		return fillBody(append(out, "", t.Muted.Render(msg)), w, h)
	}
	return fillBody(append(out, scrolledTo(c, "threads", lines, &v.top, h-len(out))...), w, h)
}
