package kit

import (
	"strings"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Rail is the way of a thing through its steps as one quiet line of w cells:
// what is behind it, where it is, what is ahead. at counts from 0; at the
// last step and done, the whole way is behind it. at may lie between two
// steps while it moves.
func Rail(t *screen.Theme, steps int, at float64, done bool, w int, loud bool) string {
	if steps < 2 || w < steps {
		return ""
	}
	p := int(at/float64(steps-1)*float64(w-1) + 0.5)
	p = max(0, min(p, w-1))
	col := t.Accent
	if loud {
		col = t.Act
	}
	dot := "●"
	if done {
		dot, col = "✓", t.OK
	}
	return Paint(t.Dim, strings.Repeat("━", p)) + Bold(col, dot) + Paint(t.Line, strings.Repeat("┄", w-1-p))
}

// Bar is done of total as w cells.
func Bar(t *screen.Theme, done, total float64, w int) string {
	if total <= 0 || w <= 0 {
		return ""
	}
	n := int(done/total*float64(w) + 0.5)
	n = max(0, min(n, w))
	return Paint(t.OK, strings.Repeat("━", n)) + Paint(t.Line, strings.Repeat("┄", w-n))
}

// Pulse is a sign for something being worked on right now. It moves, unless
// motion is off.
func Pulse(c *screen.Ctx) string {
	const frames = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"
	rs := []rune(frames)
	if !c.Motion.On() {
		return Paint(c.Theme.Accent, "▸")
	}
	return Paint(c.Theme.Accent, string(rs[int(c.Motion.Phase(1_000_000_000)*float64(len(rs)))%len(rs)]))
}
