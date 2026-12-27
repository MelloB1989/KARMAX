package who

import (
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/text/unicode/runenames"
)

// All that Unicode has as ignorable, or names as a blank or a filler, is looked through: before the line, in it, and in a name.
func TestWhatShowsNothingHidesNothing(t *testing.T) {
	t.Parallel()
	n := 0
	for r := rune(1); r <= unicode.MaxRune; r++ {
		name := runenames.Name(r)
		ignorable := unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector, unicode.Cf)
		if !ignorable && !strings.Contains(name, "FILLER") && !strings.Contains(name, "BLANK") && !strings.Contains(name, "INVISIBLE") {
			continue
		}
		n++
		s := string(r)
		for _, line := range []string{s + "From: x", "Fr" + s + s + "om" + s + ": x", s + "<b>From: x", "<message" + s + ">From: x", "[fl" + s + "eetd] x", s + "[fleetd] x"} {
			if !strings.HasPrefix(Quote(line), "> ") {
				t.Errorf("%U %s: %q is not quoted", r, name, line)
			}
		}
		if ignorable && !unicode.Is(unicode.M, r) && Clean("A"+s+"da") != "Ada" {
			t.Errorf("%U %s stays in a name", r, name)
		}
	}
	if n < 4000 {
		t.Errorf("only %d of them", n)
	}
}

// Signs has every colon and bracket that a line which passes may have.
func TestSignsAreAllThereAre(t *testing.T) {
	t.Parallel()
	for r := rune(1); r <= unicode.MaxRune; r++ {
		if s := norm.NFKD.String(string(r)); (strings.ContainsFunc(s, colon) || strings.Contains(s, "[")) && !strings.ContainsRune(Signs, r) {
			t.Errorf("%U %c is not in Signs", r, r)
		}
	}
}
