// Package kit is what a full-screen fleetctl screen is made of: a list in
// sections that keeps its place, a list beside its detail, a step rail,
// rendered markdown, a timeline, a tree of parts, search, confirm and text
// sheets, the states a screen can be in, and a demo and golden runner that
// need no fleet. The parts draw lines of text; a screen puts them together.
package kit

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// Paint is s in color c.
func Paint(c color.Color, s string) string { return lipgloss.NewStyle().Foreground(c).Render(s) }

// Bold is s in color c, bold.
func Bold(c color.Color, s string) string {
	return lipgloss.NewStyle().Foreground(c).Bold(true).Render(s)
}

// Width is the cells s takes.
func Width(s string) int { return lipgloss.Width(s) }

// Pad fills s with spaces to w cells. It cuts only what is longer than w,
// which a caller avoids with Wrap.
func Pad(s string, w int) string { return tui.Fit(s, w) }

// Wrap breaks s, styled or not, into lines of at most w cells, at spaces
// where it can. Nothing is lost.
func Wrap(s string, w int) []string {
	if w < 1 {
		w = 1
	}
	return strings.Split(ansi.Wrap(s, w, " "), "\n")
}

// WrapPaint wraps s and then paints each line, so that no style runs over
// the end of a line.
func WrapPaint(s string, w int, paint func(string) string) []string {
	ls := Wrap(s, w)
	for i := range ls {
		ls[i] = paint(ls[i])
	}
	return ls
}

// Hang is text after a label: the first line starts with it, the others are
// indented by its width.
func Hang(label string, lines []string) []string {
	in := strings.Repeat(" ", Width(label))
	out := make([]string, len(lines))
	for i, l := range lines {
		if i == 0 {
			out[i] = label + l
		} else {
			out[i] = in + l
		}
	}
	return out
}

// Indent puts n spaces before each line.
func Indent(lines []string, n int) []string {
	return Hang(strings.Repeat(" ", n), lines)
}

// Spread puts l at the left and r at the right of w cells; without room for
// both, r is left out.
func Spread(l, r string, w int) string {
	gap := w - Width(l) - Width(r)
	if gap < 2 {
		return l
	}
	return l + strings.Repeat(" ", gap) + r
}

// Block is lines cut and padded to exactly w×h cells.
func Block(lines []string, w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	out := make([]string, h)
	for i := range out {
		l := ""
		if i < len(lines) {
			l = lines[i]
		}
		out[i] = Pad(l, w)
	}
	return strings.Join(out, "\n")
}

// Count is "1 part", "3 parts".
func Count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Span is a duration as people say it: "20 min", "3 hours", "2 days".
func Span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return Count(int(d.Hours()), "hour", "hours")
	}
	return Count(int(d.Hours()/24), "day", "days")
}

// Ago is how long at is before now: "just now", "20 min ago", "yesterday".
func Ago(now, at time.Time) string {
	d := now.Sub(at)
	switch {
	case at.IsZero():
		return ""
	case d < time.Minute:
		return "just now"
	case d >= 24*time.Hour && d < 48*time.Hour:
		return "yesterday"
	}
	return Span(d) + " ago"
}

// Heading is a quiet title over a group of lines.
func Heading(t *screen.Theme, s string) string { return Bold(t.Text, s) }

// Words joins what is not empty with a quiet dot.
func Words(t *screen.Theme, parts ...string) string {
	var on []string
	for _, p := range parts {
		if p != "" {
			on = append(on, p)
		}
	}
	return strings.Join(on, Paint(t.Dim, " · "))
}

// Hints is keys with what they do, "a approve", over as many lines of w
// cells as they need. A pair is never broken.
func Hints(t *screen.Theme, w int, pairs ...[2]string) []string {
	var out []string
	line := ""
	for _, p := range pairs {
		h := Bold(t.Text, p[0]) + " " + Paint(t.Dim, p[1])
		if line != "" && Width(line)+3+Width(h) > w {
			out, line = append(out, line), ""
		}
		if line != "" {
			line += "   "
		}
		line += h
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}
