package kit

import (
	"image/color"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Event is something that happened.
type Event struct {
	At    time.Time
	Who   string
	Text  string
	Color color.Color // of its dot; nil: quiet
	// Lines draws more than Text in w cells, under it.
	Lines func(w int) []string
}

// Timeline draws events as given, usually newest first, under a title for
// each day in the person's own time zone. The result's second value is the
// line each event starts at.
func Timeline(c *screen.Ctx, ev []Event, w int) ([]string, []int) {
	var out []string
	at := make([]int, len(ev))
	day := ""
	for i, e := range ev {
		if d := Day(c.Now, e.At); d != day {
			if day != "" {
				out = append(out, "")
			}
			day = d
			out = append(out, Heading(c.Theme, d))
		}
		at[i] = len(out)
		col := e.Color
		if col == nil {
			col = c.Theme.Dim
		}
		text := Paint(c.Theme.Text, e.Text)
		if e.Who != "" {
			text = Bold(c.Theme.Text, e.Who) + "  " + text
		}
		label := Paint(c.Theme.Dim, e.At.Local().Format("15:04")) + "  " + Paint(col, "●") + " "
		out = append(out, Hang(label, Wrap(text, w-Width(label)))...)
		if e.Lines != nil {
			out = append(out, Indent(e.Lines(w-Width(label)), Width(label))...)
		}
	}
	return out, at
}

// Day is "Today", "Yesterday" or "Monday, 22 December".
func Day(now, at time.Time) string {
	n, a := now.Local(), at.Local()
	switch a.Format(time.DateOnly) {
	case n.Format(time.DateOnly):
		return "Today"
	case n.AddDate(0, 0, -1).Format(time.DateOnly):
		return "Yesterday"
	}
	if a.Year() != n.Year() {
		return a.Format("Monday, 2 January 2006")
	}
	return a.Format("Monday, 2 January")
}
