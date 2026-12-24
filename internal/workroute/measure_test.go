package workroute

import (
	"bytes"
	"strings"
	"testing"
)

func TestUnsureJoinsAreCountedOnTheirOwn(t *testing.T) {
	var tl Tally
	yes := func([]string) bool { return true }
	no := func([]string) bool { return false }
	l := &Label{Same: []string{"e0"}}
	tl.add(l, yes, true, false, false)   // right
	tl.add(l, no, true, false, false)    // wrong
	tl.add(l, yes, true, false, true)    // unsure, right
	tl.add(l, no, true, false, true)     // unsure, wrong
	tl.add(nil, no, true, false, true)   // unsure, not labelled
	tl.add(nil, no, true, true, false)   // not labelled, by fact
	tl.add(nil, no, false, false, false) // new, not labelled: nothing
	want := Tally{Right: 1, Wrong: 1, Unlabelled: 1, Missed: 3, Continues: 4, Facts: 1, Unsure: Kept{Right: 1, Wrong: 1, Unlabelled: 1}}
	if tl != want {
		t.Fatalf("got %+v, want %+v", tl, want)
	}
	var out bytes.Buffer
	Measured{Run: tl, OldPlace: 3, OldRight: 2}.Print(&out)
	for _, s := range []string{"joins    3 (1 by fact)  right    1  maybe   0  wrong   1  not labelled   1", "wrong 50.0% of labelled",
		"unsure   3, not in the joins above: right   1  maybe   0  wrong   1  not labelled   1", "a place kept for an old matter: 3 times, 2 of them"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("no %q in\n%s", s, out.String())
		}
	}
}
