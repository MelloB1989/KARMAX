package desk

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// above is the rule over an input box whose text is taller than the box:
// Claude Code shows its last rows, as long as the cursor is in them.
var above = regexp.MustCompile(`^─+ ↑ (\d+) more ─+$`)

// scrolled takes the box of a taller text apart: how many rows are above it,
// the screen's width, and what shows.
func scrolled(box string) (hidden, cols int, shown string, is bool) {
	rule, shown, _ := strings.Cut(box, "\n")
	m := above.FindStringSubmatch(rule)
	if m == nil {
		return 0, 0, "", false
	}
	hidden, err := strconv.Atoi(m[1])
	return hidden, ansi.StringWidth(rule), shown, err == nil
}

const (
	boxSides  = 2  // the columns before a box's text
	leastTail = 20 // letters: fewer may be anybody's
	leastRows = 3  // the same, where nothing says that there is more above them
)

// isEnd says that tail, without its spaces, is the end of text, and long enough to be known.
func isEnd(text, tail string) bool {
	return utf8.RuneCountInString(tail) >= leastTail && strings.HasSuffix(loose(text), tail)
}

// endsIn says that text, in a box of a screen of cols columns, shows shown as
// its end with hidden rows above it. Where Claude Code breaks a line is its
// own affair: text has that many rows for some way to break it, between
// letters at the least and only at spaces at the most, give or take one: some
// letters are not as wide there as here.
func endsIn(text, shown string, hidden, cols int) bool {
	tail, wide := loose(shown), cols-boxSides
	if wide < 10 || !isEnd(text, tail) {
		return false
	}
	rest := []rune(text)
	for left := utf8.RuneCountInString(tail); left > 0; {
		if loose(string(rest[len(rest)-1])) != "" {
			left--
		}
		rest = rest[:len(rest)-1]
	}
	head := strings.TrimRight(string(rest), " \n")
	least := strings.Count(ansi.Hardwrap(head, wide, true), "\n") + 1
	most := strings.Count(ansi.Wrap(head, wide-2, ""), "\n") + 1
	return least-1 <= hidden && hidden <= most+1
}
