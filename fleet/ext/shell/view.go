package shell

import (
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/kit"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// The frame's fixed rows: top border, tab bar, rule, rule, footer, bottom.
const frameRows = 6

func (a *app) View() tea.View {
	v := tea.NewView(a.render())
	v.AltScreen = true
	v.WindowTitle = a.o.Name
	v.ReportFocus = true
	return v
}

func (a *app) render() string {
	w, h := a.w, a.h
	if w <= 0 || h <= 0 {
		return ""
	}
	t := a.theme
	if w < 24 || h < frameRows+2 {
		return center([]string{t.Gradient(a.o.Name, true), t.Muted.Render("enlarge me")}, w, h)
	}
	side := kit.Paint(t.Grey, "│")
	row := func(s string) string { return side + " " + kit.Pad(s, w-4) + " " + side }
	rule := func(l, r string) string { return kit.Paint(t.Grey, l+strings.Repeat("─", w-2)+r) }
	bw, bh := w-4, h-frameRows

	out := []string{a.top(w), row(a.bar(bw)), rule("├", "┤")}
	if a.err != nil {
		out = append(out, row(a.trouble(bw)))
		bh--
	}
	for l := range strings.SplitSeq(a.body(bw, bh), "\n") {
		out = append(out, row(l))
	}
	return strings.Join(append(out, rule("├", "┤"), row(a.footer(bw)), rule("╰", "╯")), "\n")
}

func (a *app) body(w, h int) string {
	t, x := a.theme, a.shown()
	switch {
	case a.help:
		return kit.Block(a.helpLines(), w, h)
	case x != nil && a.sees(x):
		a.sync(x)
		x.c.W, x.c.H = w, h
		x.c.Motion.Draw()
		return kit.Block(strings.Split(tui.OnlySGR(x.s.View(&x.c, w, h)), "\n"), w, h)
	case x != nil:
		return center([]string{t.Strong.Render(line(x.s.Title()) + " is not open to you any more"), "", t.Muted.Render("tab goes to the next one")}, w, h)
	case a.err != nil:
		return center([]string{t.Muted.Render("nothing to show without " + a.o.Fleet)}, w, h)
	case !a.known:
		return center([]string{t.Gradient(a.o.Name, true), "", t.Muted.Render("connecting to " + a.o.Fleet + "…")}, w, h)
	}
	return center([]string{t.Muted.Render("there is nothing here for you yet")}, w, h)
}

// trouble is the line that says why there is no news from the fleet.
func (a *app) trouble(w int) string {
	t := a.theme
	what, why := "cannot reach "+a.o.Fleet, a.err.Error()
	var u *url.Error
	if s := refused(a.err); s != nil {
		what = a.o.Fleet + " has an error"
		switch s.Status {
		case http.StatusUnauthorized:
			what = a.o.Fleet + " does not know you: sign in again"
		case http.StatusForbidden:
			what = a.o.Fleet + " refuses you"
		}
	} else if errors.As(a.err, &u) {
		why = u.Err.Error() // without the address, which nobody can act on
	}
	again := "trying now"
	if !a.asking {
		again = "trying again in " + tui.Age(max(a.next.Sub(a.now), 0).Round(time.Second))
	}
	return ansi.Truncate(t.Danger.Render("▲ "+what)+t.Muted.Render(" · "+again+" · "+line(why)), w, "…")
}

// top is the top border with the program's name, who looks and the clock.
func (a *app) top(w int) string {
	t := a.theme
	edge := func(s string) string { return kit.Paint(t.Grey, s) }
	name := t.Gradient(a.o.Name, true)
	clock := t.Strong.Render(a.now.Format("15:04"))
	who := line(a.seen.Me.Name)
	if who == "" {
		who = line(a.seen.Me.Login)
	}
	tries := []string{clock, ""}
	if who != "" {
		tries = slices.Insert(tries, 0, t.Muted.Render(who)+edge(" ── ")+clock)
	}
	for _, right := range tries {
		tail := "─╮"
		if right != "" {
			right, tail = " "+right+" ", "─╮"
		}
		if fill := w - 4 - kit.Width(name) - kit.Width(right) - 2; fill >= 1 {
			return edge("╭─ ") + name + " " + edge(strings.Repeat("─", fill)) + right + edge(tail)
		}
	}
	return edge("╭─ ") + kit.Pad(name, w-5) + edge(" ╮")
}

// letter is the key that shows t, the i-th visible tab.
func letter(i int, t *tab) string {
	if t.Key != "" {
		return t.Key
	}
	return number(i)
}

// number is the i-th visible tab's: 1–9, then 0, then none.
func number(i int) string {
	if i > 9 {
		return "·" // no key of its own: tab goes there
	}
	return fmt.Sprint((i + 1) % 10)
}

// bar is the tabs, the shown one lit, and the link. When they do not fit,
// the others are cut to three letters, then to their keys: the shown one and
// the counts stay whole.
func (a *app) bar(w int) string {
	t := a.theme
	dot, word, c := "●", "live", color.Color(t.Green)
	switch {
	case a.away():
		word, c = "offline", t.Alert
	case a.err != nil:
		word, c = "refused", t.Alert
	case !a.known:
		dot, word, c = "○", "connecting", t.Dim
	}
	tabs := func(short int) string {
		var b strings.Builder
		for i, x := range a.visible() {
			name, k := line(x.s.Title()), letter(i, x)
			count := 0
			if n, ok := x.s.(Counter); ok {
				count = n.Count()
			}
			if x == a.shown() {
				b.WriteString(lipgloss.NewStyle().Foreground(t.Ground).Background(t.Amber).Bold(true).Render(" " + k + " " + name + " "))
			} else {
				if short >= 0 {
					name = ansi.Truncate(name, short, "")
				}
				b.WriteString(t.Muted.Render(" " + k + " "))
				if name != "" {
					b.WriteString(kit.Paint(t.Text, name+" "))
				}
			}
			if count > 99 {
				b.WriteString(kit.Paint(t.Violet, "●99+ "))
			} else if count > 0 {
				b.WriteString(kit.Paint(t.Violet, fmt.Sprintf("●%d ", count)))
			}
		}
		return b.String()
	}
	state := kit.Paint(c, dot) + t.Muted.Render(" "+word)
	bar := tabs(-1)
	if kit.Width(bar)+kit.Width(state)+1 > w {
		state = kit.Paint(c, dot)
	}
	for _, short := range []int{3, 0} {
		if kit.Width(bar)+kit.Width(state)+1 > w {
			bar = tabs(short)
		}
	}
	room := w - kit.Width(state) - 1
	return kit.Pad(ansi.Truncate(bar, room, "…"), room) + " " + state
}

// footer is the screen's keys, or a notice, and the version.
func (a *app) footer(w int) string {
	t := a.theme
	mark := ""
	if a.o.Version != "" {
		mark = t.Muted.Render(a.o.Name + " " + a.o.Version)
	}
	room := w
	if kit.Width(mark)+2 <= w/2 && mark != "" {
		room -= kit.Width(mark) + 2
	}
	if a.toast.Text != "" {
		sign := kit.Bold(t.Green, "✓ ")
		if a.toast.Err {
			sign = kit.Bold(t.Alert, "✕ ")
		}
		return kit.Spread(ansi.Truncate(sign+kit.Paint(t.Text, line(a.toast.Text)), room, "…"), mark, w)
	}
	var hints, keep []string
	hint := func(k, d string) string { return kit.Bold(t.Text, k) + " " + t.Muted.Render(d) }
	x := a.shown()
	open := x != nil && a.sees(x) && !a.help
	if open {
		for _, b := range x.s.Help() {
			if b.Enabled() {
				hints = append(hints, hint(b.Help().Key, b.Help().Desc))
			}
		}
	}
	if x == nil || a.help || !x.s.Capturing() { // else ? and q are text
		keep = []string{hint("?", "help"), hint("q", "quit")}
	}
	// The screen's last hints go first, so that ? and q stay in sight.
	sep := t.Muted.Render(" · ")
	for len(hints) > 0 && kit.Width(strings.Join(slices.Concat(hints, keep), sep)) > room {
		hints = hints[:len(hints)-1]
	}
	return kit.Spread(strings.Join(slices.Concat(hints, keep), sep), mark, w)
}

// helpLines is every key: the program's, then the shown screen's.
func (a *app) helpLines() []string {
	t := a.theme
	row := func(k, d string) string { return "  " + kit.Bold(t.Amber, kit.Pad(k, 12)) + kit.Paint(t.Text, d) }
	out := []string{t.Title.Render("Everywhere"),
		row("1-9, tab", "switch tabs (shift+tab goes back)"),
		row("?", "this help; any key closes it"),
		row("q, ctrl+c", "quit")}
	x := a.shown()
	if x == nil || !a.sees(x) {
		return out
	}
	out = append(out, "", t.Title.Render(line(x.s.Title())))
	for _, b := range slices.DeleteFunc(slices.Clone(x.s.Help()), func(b key.Binding) bool { return !b.Enabled() }) {
		out = append(out, row(b.Help().Key, b.Help().Desc))
	}
	return out
}

func center(lines []string, w, h int) string {
	out := make([]string, max(0, (h-len(lines))/2), h+len(lines))
	for _, l := range lines {
		out = append(out, strings.Repeat(" ", max(0, (w-kit.Width(l))/2))+l)
	}
	return kit.Block(out, w, h)
}

// line is s's first line without color or control characters.
func line(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(ansi.Strip(tui.OnlySGR(s))), "\n")
	return strings.TrimSpace(s)
}

var _ screen.Transport = HTTP{}
