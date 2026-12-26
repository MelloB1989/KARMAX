package kit

import (
	"strings"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// SplitAt is the width from which a list and its detail stand side by side.
const SplitAt = 96

// Split says how wide a list and the detail beside it are in w cells. In a
// narrow terminal right is 0: one after the other.
func Split(w int) (left, right int) {
	if w < SplitAt {
		return w, 0
	}
	left = max(44, min(w*42/100, 76))
	return left, w - left - 4
}

// Beside puts right next to left, h lines of both.
func Beside(left, right []string, lw, rw, h int) []string {
	out := make([]string, max(0, h))
	at := func(ls []string, i int) string {
		if i < len(ls) {
			return ls[i]
		}
		return ""
	}
	for i := range out {
		out[i] = Pad(at(left, i), lw) + "    " + Pad(at(right, i), rw)
	}
	return out
}

// Tabs is the pages of a detail with their numbers, the current one bold and
// underlined on the second line.
func Tabs(c *screen.Ctx, name string, titles []string, at int) []string {
	t := c.Theme
	var b strings.Builder
	from, wide, x := 0, 0, 0
	for i, s := range titles {
		if i > 0 {
			b.WriteString("    ")
			x += 4
		}
		n := string(rune('1' + i))
		if i == at {
			from, wide = x, Width(s)+2
			b.WriteString(Bold(t.Act, n) + " " + Bold(t.Text, s))
		} else {
			b.WriteString(Paint(t.Dim, n+" "+s))
		}
		x += Width(s) + 2
	}
	l := int(c.Motion.Spring("tabs:"+name, float64(from)) + 0.5)
	r := int(c.Motion.Spring("tabw:"+name, float64(wide)) + 0.5)
	return []string{b.String(), strings.Repeat(" ", max(0, l)) + Paint(t.Act, strings.Repeat("━", max(0, r)))}
}
