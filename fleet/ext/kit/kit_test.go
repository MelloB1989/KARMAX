package kit

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

func testCtx() *screen.Ctx {
	return &screen.Ctx{Now: time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC), Theme: tui.ScreenTheme(tui.NewTheme(true)), Motion: screen.NewMotion(false)}
}

func rows(ids ...string) []Section {
	var its []Item
	for _, id := range ids {
		its = append(its, Item{ID: id, Lines: func(int, bool) []string { return []string{id, "  about " + id} }})
	}
	return []Section{{Title: "All", Items: its}}
}

func lineOf(ls []string, s string) int {
	for i, l := range ls {
		if strings.Contains(ansi.Strip(l), s) {
			return i
		}
	}
	return -1
}

func TestListKeepsWhatIsReadInPlace(t *testing.T) {
	c := testCtx()
	var l List
	var ids []string
	for i := range 20 {
		ids = append(ids, fmt.Sprintf("row%02d", i))
	}
	l.Set(rows(ids...))
	l.View(c, 40, 12)
	l.Move(10)
	before := lineOf(l.View(c, 40, 12), "▌ row10")
	if before < 0 {
		t.Fatal("the selected row is not in view")
	}
	l.Set(rows(append([]string{"new1", "new2"}, ids...)...))
	if got := lineOf(l.View(c, 40, 12), "▌ row10"); got != before {
		t.Errorf("the selected row went from line %d to %d", before, got)
	}
	l.Set(rows("row01", "row02")) // the row is gone: the nearest one is selected
	if l.Selected() != "row02" {
		t.Errorf("selected %q", l.Selected())
	}
	l.Set(nil)
	if l.Selected() != "" || l.Move(1) {
		t.Error("an empty list has a selection")
	}
}

func TestListSelectedRowIsAlwaysInView(t *testing.T) {
	c := testCtx()
	l := List{Gap: 1}
	var ids []string
	for i := range 60 {
		ids = append(ids, fmt.Sprintf("row%02d", i))
	}
	l.Set(rows(ids...))
	for _, h := range []int{2, 3, 5, 12, 40} {
		for _, k := range []string{"end", "home", "pgdown", "down", "pgup", "end", "up"} {
			l.Key(k)
			if v := l.View(c, 30, h); len(v) != h || lineOf(v, "▌ "+l.Selected()) < 0 {
				t.Fatalf("height %d after %s: %s is not in view", h, k, l.Selected())
			}
		}
	}
}

func TestTreeDrawsEveryPartOnce(t *testing.T) {
	c := testCtx()
	node := func(id string, after ...string) Node {
		return Node{ID: id, After: after, Lines: func(_ int, also []string) []string {
			return []string{"<" + id + ">" + strings.Join(also, "+")}
		}}
	}
	got := ansi.Strip(strings.Join(Tree(c.Theme, []Node{node("db"), node("api", "db"), node("events", "db"),
		node("web", "api", "events"), node("x", "y"), node("y", "x"), node("lost", "nowhere")}, 60), "\n"))
	for _, id := range []string{"db", "api", "events", "web", "x", "y", "lost"} {
		if n := strings.Count(got, "<"+id+">"); n != 1 {
			t.Errorf("%s is drawn %d times:\n%s", id, n, got)
		}
	}
	if !strings.Contains(got, "│  └─ <web>events") {
		t.Errorf("web does not hang under api:\n%s", got)
	}
}

func TestMarkdownFitsAndDropsEscapes(t *testing.T) {
	c := testCtx()
	var m Markdown
	md := "## Problem\n\nSome *text* that is long enough to wrap in a narrow column.\x1b]52;c;x\x07\n\n- one\n- two\n\n```\n" + strings.Repeat("x", 90) + "\n```\n"
	ls := m.Lines(c.Theme, md, 30)
	for _, l := range ls {
		if Width(l) > 30 {
			t.Errorf("too wide: %q", ansi.Strip(l))
		}
	}
	all := strings.Join(ls, "\n")
	if strings.Contains(all, "]52;c;x\x07") || strings.Contains(all, "\x1b]52") {
		t.Error("an escape sequence of the text is let through")
	}
	if n := strings.Count(ansi.Strip(all), "x"); n < 90 {
		t.Errorf("text is lost: %d of 90", n)
	}
}

func TestBulletsHang(t *testing.T) {
	c := testCtx()
	var m Markdown
	md := "Before it.\n\n- one *two* three four five six\n- seven\n  - eight nine ten eleven twelve\n\n1. first second third fourth\n\nAfter the list there is more.\n"
	got := ansi.Strip(strings.Join(m.Lines(c.Theme, md, 18), "\n"))
	for _, want := range []string{"• one two three\n  four five six\n• seven\n", "  • eight nine ten\n    eleven twelve\n", "1. first second\n   third fourth\n", "\nAfter the list\nthere is more."} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for l := range strings.SplitSeq(got, "\n") {
		if Width(l) > 18 {
			t.Errorf("too wide: %q", l)
		}
	}
}

func TestBreakAtASlash(t *testing.T) {
	const a = "https://github.com/example-org/intents/blob/main/x/intent.md"
	ls := Break(a, 32, func(s string) string { return s })
	if strings.Join(ls, "") != a || ls[0] != "https://github.com/example-org/" {
		t.Errorf("%q", ls)
	}
	if ls := Break(strings.Repeat("日", 5), 1, func(s string) string { return s }); strings.Join(ls, "") != strings.Repeat("日", 5) {
		t.Errorf("%q", ls)
	}
}

func TestConfirmNeedsYAndTheEnd(t *testing.T) {
	c := testCtx()
	body := func(int) []Piece {
		out := []Piece{{Lines: []string{"what"}}}
		for i := range 8 {
			out = append(out, Piece{Lines: []string{fmt.Sprint("point ", i)}, One: "point", Many: "points"})
		}
		return append(out, Piece{Lines: []string{"asked by Ram"}, One: "who asked"})
	}
	s := Confirm{Title: "Do it?", Do: "do it", Body: body}
	s.View(c, 60, 40)
	for k, want := range map[string]Answer{"enter": Open, "a": Open, "y": Yes, "n": No, "esc": No} {
		if got := s.Key(k); got != want {
			t.Errorf("%s: %v", k, got)
		}
	}
	s.Busy = "doing it"
	if s.Key("y") != Open {
		t.Error("y counts twice")
	}

	s = Confirm{Title: "Do it?", Do: "do it", Body: body}
	v := ansi.Strip(strings.Join(s.View(c, 60, 13), "\n"))
	if s.Key("y") != Open || strings.Contains(v, "yes") || !strings.Contains(v, "more points, who asked") {
		t.Errorf("the end was not in view, but y works or nothing says it:\n%s", v)
	}
	for range 8 {
		s.Key("space")
		v = ansi.Strip(strings.Join(s.View(c, 60, 13), "\n"))
	}
	if !strings.Contains(v, "asked by Ram") || !strings.Contains(v, "y yes, do it") || s.Key("y") != Yes {
		t.Errorf("at the end y does not work:\n%s", v)
	}
	s.Key("home")
	s.View(c, 60, 13)
	if s.Key("y") != Yes {
		t.Error("what was seen is forgotten")
	}
}

func TestConfirmWaitsAndStops(t *testing.T) {
	c := testCtx()
	s := Confirm{Title: "Do it?", Do: "do it", Wait: "Looking it up", Body: func(int) []Piece { return []Piece{{Lines: []string{"what"}}} }}
	see := func() string { return ansi.Strip(strings.Join(s.View(c, 60, 20), "\n")) }
	if v := see(); s.Key("y") != Open || strings.Contains(v, "yes") || !strings.Contains(v, "Looking it up") || s.Key("n") != No {
		t.Errorf("while it waits:\n%s", v)
	}
	s.Wait, s.Stop = "", "It is closed"
	if v := see(); s.Key("y") != Open || strings.Contains(v, "yes") || !strings.Contains(v, "✕ It is closed") || s.Key("n") != No {
		t.Errorf("when it cannot be done:\n%s", v)
	}
	s.Stop = ""
	if see(); s.Key("y") != Yes {
		t.Error("y does not work after that")
	}
}

// The end that was in view counts for that content alone.
func TestConfirmBeginsAnewWithItsContent(t *testing.T) {
	c := testCtx()
	lines := func(n int, last string) func(int) []Piece {
		return func(int) []Piece {
			out := []Piece{}
			for i := range n {
				out = append(out, Piece{Lines: []string{fmt.Sprint("point ", i)}, One: "point", Many: "points"})
			}
			return append(out, Piece{Lines: []string{last}})
		}
	}
	for name, change := range map[string]func(s *Confirm){
		"body":  func(s *Confirm) { s.Body = lines(20, "another end") },
		"title": func(s *Confirm) { s.Title = "Do that?" },
		"do":    func(s *Confirm) { s.Do = "do that" },
	} {
		s := Confirm{Title: "Do it?", Do: "do it", Body: lines(20, "the end")}
		read := func() {
			for range 20 {
				s.View(c, 60, 13)
				s.Key("space")
			}
			s.View(c, 60, 13)
		}
		read()
		s.View(c, 40, 13)
		if s.Key("y") != Yes {
			t.Errorf("%s: a narrower window is not other content", name)
		}
		change(&s)
		if s.Key("y") != Open {
			t.Errorf("%s: y works before the new content is drawn", name)
		}
		if v := ansi.Strip(strings.Join(s.View(c, 60, 13), "\n")); s.Key("y") != Open || !strings.Contains(v, "point 0") {
			t.Errorf("%s: y works, or it does not begin at the top:\n%s", name, v)
		}
		if read(); s.Key("y") != Yes {
			t.Errorf("%s: y does not work once it was read", name)
		}
	}

	// What stood while it was looked up is not what is confirmed.
	for name, s := range map[string]*Confirm{"wait": {Wait: "Looking it up"}, "stop": {Stop: "It is closed"}} {
		s.Title, s.Do, s.Body = "Do it?", "do it", lines(0, "one line")
		s.View(c, 60, 13)
		s.Wait, s.Stop, s.Body = "", "", lines(20, "the end")
		if s.View(c, 60, 13); s.Key("y") != Open {
			t.Errorf("%s: y works on lines nobody saw", name)
		}
	}
}

func TestOneLineSheet(t *testing.T) {
	s := TextSheet{OneLine: true}
	s.Focus("")
	s.Update(Key("a"))
	if a, _ := s.Update(Key("enter")); a != Yes || s.Value() != "a" {
		t.Errorf("answer %v, text %q", a, s.Value())
	}
}

func TestTextSheetKeepsItsText(t *testing.T) {
	var s TextSheet
	s.Focus("")
	for _, k := range []string{"a", "enter", "b"} {
		s.Update(Key(k))
	}
	if a, _ := s.Update(Key("esc")); a != No {
		t.Error("esc does not close")
	}
	s.Focus("")
	if a, _ := s.Update(Key("ctrl+s")); a != Yes || s.Value() != "a\nb" {
		t.Errorf("answer %v, text %q", a, s.Value())
	}
}

func TestWidthIsTheTerminalsWidth(t *testing.T) {
	for _, s := range []string{"", "plain text", "━━●┄┄ ✓ ▌", "\x1b[1;38;2;1;2;3mred\x1b[0m x", "\x1b[mx", "日本 é e\u0301", "─\u0301x", "👩‍💻 dev", "a\tb", "\x1b]8;;u\x07link\x1b]8;;\x07"} {
		if got, want := Width(s), lipgloss.Width(s); got != want {
			t.Errorf("%q: %d, want %d", s, got, want)
		}
		if got := lipgloss.Width(Pad(s, 30)); got != 30 {
			t.Errorf("%q padded to %d", s, got)
		}
	}
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{10 * time.Second: "just now", 20 * time.Minute: "20 min ago",
		time.Hour: "1 hour ago", 25 * time.Hour: "yesterday", 72 * time.Hour: "3 days ago"} {
		if got := Ago(now, now.Add(-d)); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// Foreign text reaches the terminal without anything that acts on it.
func TestTheKitLetsNoControlStringThrough(t *testing.T) {
	c := testCtx()
	const bad = "a\x1b]52;c;Zm9v\ab\u009b2Jc\u202ed\x1b[2J"
	var md Markdown
	for name, got := range map[string]string{
		"Paint": Paint(c.Theme.Text, bad), "Bold": Bold(c.Theme.Text, bad), "Heading": Heading(c.Theme, bad),
		"Wrap": strings.Join(Wrap(bad, 40), "\n"), "Markdown": strings.Join(md.Lines(c.Theme, bad, 40), "\n"),
	} {
		if got == "" || got != tui.OnlySGR(got) {
			t.Errorf("%s: %q", name, got)
		}
	}
}
