package kit

import (
	"strings"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Item is a row of a List. ID stays the same as the data changes.
type Item struct {
	ID string
	// Lines draws the row in w cells, as many lines as it needs.
	Lines func(w int, selected bool) []string
}

// Section is rows under a title. An empty one is left out, unless Empty says
// what to write there.
type Section struct {
	Title string // styled, of one or more lines
	Items []Item
	Empty string // styled
}

// List is sections of rows of any height, one of them selected. The
// selection follows the row's ID, and new data does not move the row that is
// being read: the list scrolls under it instead.
type List struct {
	Name string // its key among the motions; one per list on a screen
	Gap  int    // empty lines between rows
	// Dense leaves out the empty line between sections, for a small window.
	Dense bool

	sections []Section
	id       string
	index    int // the selected row's place, for when its ID goes away
	top      int // the first line shown
	row      int // the line of the window that the selected row was drawn at
	known    bool
	moved    bool // by the person, since the last View
	h        int
	perPage  int
}

// Set gives the list its data.
func (l *List) Set(s []Section) {
	l.sections = s
	ids := l.ids()
	for i, id := range ids {
		if id == l.id {
			l.index = i
			return
		}
	}
	l.index = max(0, min(l.index, len(ids)-1))
	l.id = ""
	if len(ids) > 0 {
		l.id = ids[l.index]
	}
	l.known = false
}

// Refresh replaces how the rows are drawn. They are the same rows in the
// same order as those of the last Set.
func (l *List) Refresh(s []Section) { l.sections = s }

func (l *List) ids() []string {
	var out []string
	for _, s := range l.sections {
		for _, it := range s.Items {
			out = append(out, it.ID)
		}
	}
	return out
}

// Len is the number of rows.
func (l *List) Len() int { return len(l.ids()) }

// Selected is the selected row's ID, "" in an empty list.
func (l *List) Selected() string { return l.id }

// Select moves to the row with this ID, if there is one.
func (l *List) Select(id string) bool {
	for i, x := range l.ids() {
		if x == id {
			l.id, l.index, l.moved = id, i, true
			return true
		}
	}
	return false
}

// Move goes n rows down (up when negative) and reports whether it moved.
func (l *List) Move(n int) bool {
	ids := l.ids()
	if len(ids) == 0 {
		return false
	}
	to := max(0, min(l.index+n, len(ids)-1))
	if to == l.index {
		if n < 0 {
			l.moved, l.top = true, 0 // the titles over the first row
		}
		return false
	}
	l.index, l.id, l.moved = to, ids[to], true
	return true
}

// Key handles the keys that move in a list.
func (l *List) Key(k string) bool {
	page := max(1, l.perPage-1)
	switch k {
	case "down", "j":
		l.Move(1)
	case "up", "k":
		l.Move(-1)
	case "pgdown", "ctrl+d":
		l.Move(page)
	case "pgup", "ctrl+u":
		l.Move(-page)
	case "home":
		l.Move(-l.Len())
	case "end", "G":
		l.Move(l.Len())
	default:
		return false
	}
	return true
}

// Height is the lines that sections would take in w cells, with the list's
// Gap: for a screen that shows as many rows as there is room for.
func (l *List) Height(c *screen.Ctx, sections []Section, w int) int {
	lines, _, _, _ := l.lines(c, sections, w)
	return len(lines)
}

// lines draws sections: the lines, those of the selected row, and how many
// rows there are.
func (l *List) lines(c *screen.Ctx, sections []Section, w int) (lines []string, from, to, n int) {
	for _, s := range sections {
		if len(s.Items) == 0 && s.Empty == "" {
			continue
		}
		if len(lines) > 0 && !l.Dense {
			lines = append(lines, "")
		}
		if s.Title != "" {
			for x := range strings.SplitSeq(s.Title, "\n") {
				lines = append(lines, "  "+x)
			}
		}
		if len(s.Items) == 0 {
			for _, e := range Wrap(s.Empty, w-2) {
				lines = append(lines, "  "+e)
			}
		}
		for i, it := range s.Items {
			if i > 0 {
				for range l.Gap {
					lines = append(lines, "")
				}
			}
			sel := it.ID == l.id
			mark := "  "
			if sel {
				mark, from = Bold(c.Theme.Act, "▌")+" ", len(lines)
			}
			for _, x := range it.Lines(w-2, sel) {
				lines = append(lines, mark+x)
			}
			if sel {
				to = len(lines)
			}
			n++
		}
	}
	return lines, from, to, n
}

// View draws the list in w×h cells.
func (l *List) View(c *screen.Ctx, w, h int) []string {
	if h <= 0 || w <= 2 {
		return nil
	}
	if l.h != h {
		l.h, l.known = h, false
	}
	lines, from, to, n := l.lines(c, l.sections, w)
	if n > 0 {
		l.perPage = max(1, h*n/max(1, len(lines)))
	}
	switch {
	case l.known && !l.moved: // new data above the row: it stays on its line
		l.top = from - l.row
	case from-1 < l.top:
		l.top = from - 2
		if l.index == 0 {
			l.top = 0
		}
	case to+1 > l.top+h:
		l.top = to + 1 - h
	}
	if from < l.top || to-from > h {
		l.top = from
	} else if to > l.top+h {
		l.top = to - h
	}
	l.top = max(0, min(l.top, len(lines)-h))
	l.row, l.known, l.moved = from-l.top, true, false

	top := l.top
	if l.Name != "" {
		top = int(c.Motion.Spring("list:"+l.Name, float64(l.top)) + 0.5)
		top = max(0, min(top, len(lines)-1))
	}
	out := make([]string, h)
	for i := range out {
		if top+i < len(lines) {
			out[i] = lines[top+i]
		}
	}
	return More(c.Theme, out, top, len(lines), w)
}

// More marks at the right edge that lines go on above or below the window.
func More(t *screen.Theme, window []string, top, total, w int) []string {
	h := len(window)
	if h < 3 {
		return window
	}
	mark := func(i int, s string) {
		if Width(window[i]) <= w-2 {
			window[i] = window[i] + strings.Repeat(" ", w-1-Width(window[i])) + Paint(t.Dim, s)
		}
	}
	if top > 0 {
		mark(0, "↑")
	}
	if top+h < total {
		mark(h-1, "↓")
	}
	return window
}
