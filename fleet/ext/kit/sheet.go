package kit

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Answer is what a person did with a sheet.
type Answer int

const (
	Open Answer = iota // nothing yet
	Yes
	No
)

// Piece is a part of what a Confirm shows. When it is below the window the
// sheet says so by its name: "4 more points, who asked".
type Piece struct {
	Lines []string
	One   string // what it is, "point"; "" for what needs no name
	Many  string // "points", when several pieces are the same kind of thing
}

// sheetWidth is the widest a Confirm gets.
const sheetWidth = 90

// Confirm asks before something is done that others see. Only y does it:
// enter, which a hand presses by habit, does not. And y does it only when
// the end of what is about to happen has been in view: another Title, Body
// or Do is read from the start again.
type Confirm struct {
	Title string
	Body  func(w int) []Piece // what is about to happen, in plain words
	Do    string              // what y does: "approve and merge it"
	Busy  string              // while it is being done; keys do nothing then
	Err   string              // why it did not work
	Wait  string              // what is looked up first; until then y does nothing
	Stop  string              // why it cannot be done at all: there is no y
	page  Pager
	seen  bool   // the end was in view
	told  bool   // y came before that
	of    string // the content both are about
}

// content is what a person says yes to, the same at every width of the window.
func (s *Confirm) content() string {
	var b strings.Builder
	b.WriteString(s.Title + "\x00" + s.Do)
	for _, p := range s.Body(sheetWidth - 2) {
		for _, l := range p.Lines {
			b.WriteString("\x00" + ansi.Strip(l)) // its colours are not content
		}
	}
	return b.String()
}

// Key takes every key while the sheet is open.
func (s *Confirm) Key(k string) Answer {
	if s.Busy != "" {
		return Open
	}
	switch k {
	case "y", "Y":
		if s.Wait != "" || s.Stop != "" {
			return Open
		}
		if s.seen && s.of == s.content() { // it may have changed since it was drawn
			return Yes
		}
		s.told = true
	case "n", "N", "esc", "q":
		return No
	case "enter":
		if !s.seen {
			s.page.Key("space")
		}
	default:
		s.page.Key(k)
	}
	return Open
}

// View draws the sheet in w×h cells. What y does is always in view.
func (s *Confirm) View(c *screen.Ctx, w, h int) []string {
	if of := s.content(); of != s.of {
		s.of, s.seen, s.told = of, false, false
		s.page.Top()
	}
	t := c.Theme
	in := max(10, min(w-4, sheetWidth))
	head := append(WrapPaint(s.Title, in, func(x string) string { return Bold(t.Text, x) }), "")
	var body []string
	pieces := s.Body(in - 2)
	ends := make([]int, len(pieces))
	for i, p := range pieces {
		body = append(body, p.Lines...)
		ends[i] = len(body)
	}
	text := func(x string) string { return Paint(t.Text, x) }
	var foot []string
	if s.Err != "" {
		foot = append(Hang(Bold(t.Bad, "✕ "), WrapPaint(s.Err, in-2, text)), "")
	}
	can := s.Wait == "" && s.Stop == ""
	if s.Stop != "" {
		foot = append(foot, Hang(Bold(t.Bad, "✕ "), WrapPaint(s.Stop, in-2, text))...)
	} else if s.Wait != "" {
		foot = append(foot, Pulse(c)+" "+Paint(t.Text, s.Wait))
	}
	yes := slices.Clone(foot)
	if can {
		yes = append(yes, Hang(Bold(t.Act, "y")+" ", WrapPaint("yes, "+s.Do, in-2, func(x string) string { return Bold(t.Text, x) }))...)
	}
	yes = append(yes, Bold(t.Text, "n")+" "+Paint(t.Dim, "no, go back"))
	if s.Busy != "" {
		yes = []string{Pulse(c) + " " + Paint(t.Text, s.Busy)}
	}
	if len(body) <= max(1, h-len(head)-len(yes)-2) {
		s.seen = true
		return sheet(c, head, body, yes, &s.page, w, h)
	}
	// The foot has the same height at the end as before it, so that nothing
	// jumps: a line for what is below, the note and the keys.
	const below = 3
	room := max(1, h-len(head)-len(foot)-below-3)
	window := s.page.View(c, body, in, room)
	if s.page.AtEnd() {
		s.seen = true
	}
	more := ""
	if !s.page.AtEnd() {
		more = Bold(t.Act, "↓") + "  " + Paint(t.Text, Wrap(rest(pieces, ends, s.page.At()+room), in-3)[0])
	}
	out := append(append([]string{""}, head...), window...)
	out = append(out, more, "")
	out = append(out, foot...)
	switch {
	case s.Busy != "":
		out = append(out, Pulse(c)+" "+Paint(t.Text, s.Busy))
	case s.seen:
		out = append(out, yes[len(foot):]...)
	default:
		if s.told && can {
			out = append(out, Paint(t.Text, "Read to the end first. Then y works."))
		}
		out = append(out, Hints(t, in, [2]string{"space", "read on"}, [2]string{"n", "no, go back"})...)
	}
	return Indent(out, 2)
}

// rest names the pieces that end below line.
func rest(pieces []Piece, ends []int, line int) string {
	var order []string
	n := map[string]int{}
	many := map[string]string{}
	for i, p := range pieces {
		if ends[i] <= line || p.One == "" {
			continue
		}
		if n[p.One] == 0 {
			order = append(order, p.One)
		}
		n[p.One]++
		many[p.One] = p.Many
	}
	for i, k := range order {
		if many[k] != "" {
			order[i] = Count(n[k], "more "+k, "more "+many[k])
		}
	}
	if len(order) == 0 {
		return "it goes on"
	}
	return strings.Join(order, ", ")
}

func sheet(c *screen.Ctx, head, body, foot []string, p *Pager, w, h int) []string {
	room := max(1, h-len(head)-len(foot)-2)
	if len(body) > room {
		body = p.View(c, body, min(w-4, 92), room)
	}
	out := append([]string{""}, head...)
	out = append(out, body...)
	out = append(out, "")
	return Indent(append(out, foot...), 2)
}

// TextSheet is a sheet for a text of several lines. What was written stays
// in it until Reset.
type TextSheet struct {
	Title string
	About string // under the title: what happens with the text
	Do    string // what ctrl+s does: "send it"
	Busy  string
	Err   string
	// OneLine is for a text without line breaks, such as a link: enter sends.
	OneLine bool
	area    textarea.Model
	made    bool
}

// Focus readies the field for typing. Its cursor does not blink, so there is
// nothing to wait for.
func (s *TextSheet) Focus(placeholder string) {
	if !s.made {
		s.area, s.made = textarea.New(), true
		s.area.ShowLineNumbers = false
		s.area.Prompt = ""
		s.area.CharLimit = 20000
		st := s.area.Styles()
		st.Cursor.Blink = false // a blink is a message without end, also before the first View
		s.area.SetStyles(st)
	}
	s.area.Placeholder = placeholder
	s.area.Focus()
}

// Reset forgets the text.
func (s *TextSheet) Reset() {
	if s.made {
		s.area.Reset()
	}
	s.Err, s.Busy = "", ""
}

// Value is the text without the space around it.
func (s *TextSheet) Value() string {
	if !s.made {
		return ""
	}
	return strings.TrimSpace(s.area.Value())
}

// Update takes every message while the sheet is open.
func (s *TextSheet) Update(msg tea.Msg) (Answer, tea.Cmd) {
	if s.Busy != "" || !s.made {
		return Open, nil
	}
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc":
			return No, nil
		case "enter", "ctrl+s":
			if k.String() == "enter" && !s.OneLine {
				break
			}
			if s.Value() == "" {
				s.Err = "Write something first."
				return Open, nil
			}
			return Yes, nil
		}
		s.Err = ""
	}
	var cmd tea.Cmd
	s.area, cmd = s.area.Update(msg)
	return Open, cmd
}

// View draws the sheet in w×h cells.
func (s *TextSheet) View(c *screen.Ctx, w, h int) []string {
	t := c.Theme
	in := max(10, min(w-4, 90))
	head := WrapPaint(s.Title, in, func(x string) string { return Bold(t.Text, x) })
	if s.About != "" {
		head = append(head, WrapPaint(s.About, in, func(x string) string { return Paint(t.Dim, x) })...)
	}
	head = append(head, "")
	var foot []string
	if s.Err != "" {
		foot = Hang(Bold(t.Bad, "✕ "), WrapPaint(s.Err, in-2, func(x string) string { return Paint(t.Text, x) }))
	}
	if s.Busy != "" {
		foot = append(foot, Pulse(c)+" "+Paint(t.Text, s.Busy))
	} else {
		send := "ctrl+s"
		if s.OneLine {
			send = "enter"
		}
		foot = append(foot, Hints(t, in, [2]string{send, s.Do}, [2]string{"esc", "go back, the text stays"})...)
	}
	var body []string
	if s.made {
		st := textarea.DefaultStyles(t.Dark)
		text := lipgloss.NewStyle().Foreground(t.Text)
		st.Focused = textarea.StyleState{Text: text, CursorLine: text, Placeholder: lipgloss.NewStyle().Foreground(t.Dim)}
		st.Blurred = st.Focused
		st.Cursor.Color, st.Cursor.Blink = t.Act, false
		s.area.SetStyles(st)
		s.area.SetWidth(in - 2)
		high := max(1, min(12, h-len(head)-len(foot)-3))
		if s.OneLine {
			high = 1
		}
		s.area.SetHeight(high)
		for l := range strings.SplitSeq(s.area.View(), "\n") {
			body = append(body, Paint(t.Accent, "┃")+" "+l)
		}
	}
	return sheet(c, head, body, foot, &Pager{}, w, h)
}

// Search is a one-line field that filters as one types.
type Search struct {
	in   textinput.Model
	made bool
	on   bool
}

// Open begins typing.
func (s *Search) Open() {
	if !s.made {
		s.in, s.made = textinput.New(), true
		s.in.Prompt = ""
		st := s.in.Styles()
		st.Cursor.Blink = false
		s.in.SetStyles(st)
	}
	s.on = true
	s.in.Focus()
}

// Typing reports that the field takes the keys.
func (s *Search) Typing() bool { return s.on }

// Text is what is searched for, "" for nothing.
func (s *Search) Text() string {
	if !s.made {
		return ""
	}
	return strings.TrimSpace(s.in.Value())
}

// Clear ends the search.
func (s *Search) Clear() {
	s.on = false
	if s.made {
		s.in.SetValue("")
		s.in.Blur()
	}
}

// Update takes a message while Typing: enter keeps the search and gives the
// keys back, esc clears it.
func (s *Search) Update(msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "enter":
			s.on = false
			s.in.Blur()
			return nil
		case "esc":
			s.Clear()
			return nil
		}
	}
	var cmd tea.Cmd
	s.in, cmd = s.in.Update(msg)
	return cmd
}

// View is the field's line with how much was found.
func (s *Search) View(t *screen.Theme, found, w int) string {
	n := Paint(t.Dim, Count(found, "match", "matches"))
	if !s.on {
		return Bold(t.Act, "/ ") + Paint(t.Text, s.Text()) + "   " + n + Paint(t.Dim, " · esc shows all")
	}
	st := textinput.DefaultStyles(t.Dark)
	st.Focused.Text = lipgloss.NewStyle().Foreground(t.Text)
	st.Cursor.Color, st.Cursor.Blink = t.Act, false
	s.in.SetStyles(st)
	s.in.SetWidth(max(10, min(40, w-20)))
	return Bold(t.Act, "/ ") + s.in.View() + "  " + n
}

// Match reports that every word of query is in one of the texts, in any
// case.
func Match(query string, texts ...string) bool {
	all := strings.ToLower(strings.Join(texts, "\n"))
	for _, q := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(all, q) {
			return false
		}
	}
	return true
}
