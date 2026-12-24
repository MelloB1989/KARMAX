package runtime

import (
	"fmt"
	"testing"
)

// The whole table: every writer, saying, code and number open.
func TestTheDecisionTable(t *testing.T) {
	want := func(w writer, s saying, named, request bool, open int) outcome {
		switch {
		case w == byKarmax && named && !request, w == byOther && named:
			return voidCode
		case w != byOperator:
			return nothing
		case s == clearYes && (named || open == 1):
			return approve
		case s == clearNo && (named || open == 1):
			return reject
		}
		return leaveOpen
	}
	n := 0
	for _, w := range []writer{byOperator, byKarmax, byOther} {
		for _, s := range []saying{clearYes, clearNo, asking, otherWords} {
			for _, named := range []bool{true, false} {
				for _, request := range []bool{true, false} {
					for _, open := range []int{1, 2} {
						n++
						if got, w2 := decision(w, s, named, request, open), want(w, s, named, request, open); got != w2 {
							t.Errorf("writer %d saying %d named %v request %v open %d: %d, want %d", w, s, named, request, open, got, w2)
						}
					}
				}
			}
		}
	}
	if n != 96 {
		t.Errorf("%d cases", n)
	}
	// Only a message not by the operator voids; the operator never does.
	for _, s := range []saying{clearYes, clearNo, asking, otherWords} {
		if decision(byOperator, s, true, false, 2) == voidCode {
			t.Errorf("the operator's %d voided", s)
		}
	}
}

// What a message says, read from its words.
func TestWhatAMessageSays(t *testing.T) {
	code := "7QK4M"
	for text, want := range map[string]saying{
		"yes " + code:                       clearYes,
		"Reply: yes " + code + ".":          clearYes,
		"no " + code:                        clearNo,
		"ok, what is " + code + " for?":     asking,
		"wait with " + code:                 otherWords,
		"yes " + code + " but only the old": otherWords,
		"yes":                               clearYes,
		"no":                                clearNo,
		"one sec, reading":                  otherWords,
		"which one?":                        asking,
	} {
		if got := sayingOf(text, code); got != want {
			t.Errorf("%q: %s, want %s", text, fmt.Sprint(got), fmt.Sprint(want))
		}
	}
}
