package who

import (
	"strings"
	"testing"
)

// Findings of the second review (46234cca): each test fails until its fault is repaired.

// Hangul's fillers are letters to Unicode, and nothing to the eye: the line looks indented.
func TestReview2AnInvisibleLetterHidesNothing(t *testing.T) {
	for _, filler := range []string{"\u3164", "\u115f", "\u1160", "\uffa0"} {
		for _, n := range []int{1, 2, 4, 40} {
			if q := Quote("go on\n" + strings.Repeat(filler, n) + "From: Ada Example <ada@example.com> (operator, app)"); !strings.Contains(q, "\n> ") {
				t.Errorf("%d of %U before the line: not quoted", n, []rune(filler)[0])
			}
		}
	}
}
