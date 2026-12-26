package kit

import (
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Note is a calm message in the middle of an empty place: a title and what
// to do about it.
func Note(t *screen.Theme, title, text string, w, h int) []string {
	in := max(10, min(w-4, 60))
	ls := WrapPaint(title, in, func(s string) string { return Bold(t.Text, s) })
	if text != "" {
		ls = append(ls, "")
		for p := range strings.SplitSeq(text, "\n") {
			ls = append(ls, WrapPaint(p, in, func(s string) string { return Paint(t.Dim, s) })...)
		}
	}
	out := make([]string, max(0, (h-len(ls))/3), max(h, len(ls)))
	for _, l := range ls {
		out = append(out, strings.Repeat(" ", max(0, (w-Width(l))/2))+l)
	}
	return out
}

// Loading is the first load: the shape of what is to come.
func Loading(c *screen.Ctx, what string, w, h int) []string {
	out := []string{"  " + Pulse(c) + " " + Paint(c.Theme.Dim, what), ""}
	for i := 0; len(out)+3 <= h && i < 6; i++ {
		a, b := min(w-4, 38-(i*7)%13), min(w-4, 26-(i*5)%11)
		out = append(out, "  "+Paint(c.Theme.Line, strings.Repeat("▬", max(0, a))),
			"  "+Paint(c.Theme.Line, strings.Repeat("┄", max(0, b))), "")
	}
	return out
}

// Offline is one line over old data that says how old it is and why.
func Offline(c *screen.Ctx, at time.Time, why string, w int) []string {
	s := "No connection. This is what was seen " + Ago(c.Now, at)
	if at.IsZero() {
		s = "No connection"
	}
	if why != "" {
		s += ": " + why
	}
	return Hang(Bold(c.Theme.Bad, "▲ "), WrapPaint(s, w-2, func(s string) string { return Paint(c.Theme.Text, s) }))
}
