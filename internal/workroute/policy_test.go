package workroute

import (
	"reflect"
	"testing"
	"time"
)

// answers is a decider's reply per ask: which was chosen, and each P.
func answers(choice string, ps ...float64) answer {
	return answer{choice: choice, p: ps}
}

func TestCuts(t *testing.T) {
	open := candidate{item: "a"}
	other := candidate{item: "b"}
	near := candidate{item: "a", justBefore: true}
	only := candidate{item: "a", linkOnly: true}
	for name, tc := range map[string]struct {
		cands []candidate
		asks  []answer
		want  verdict
		asked int
	}{
		"at the cut, twice confirmed":      {[]candidate{open}, []answer{answers("A", .84), answers("A", .85), answers("A", .84)}, verdict{join: 0, p: .84}, 3},
		"well over the cut asks once":      {[]candidate{open}, []answer{answers("A", .95)}, verdict{join: 0, p: .95}, 1},
		"0.88 is still near":               {[]candidate{open}, []answer{answers("A", .88), answers("A", .80), answers("A", .82)}, verdict{join: -1, p: .82, links: []link{{0, .82}}}, 3},
		"0.80 is still near":               {[]candidate{open}, []answer{answers("A", .80), answers("A", .86), answers("A", .85)}, verdict{join: 0, p: .85}, 3},
		"0.79 is not near":                 {[]candidate{open}, []answer{answers("A", .79)}, verdict{join: -1, p: .79, links: []link{{0, .79}}}, 1},
		"just before joins at 0.75":        {[]candidate{near}, []answer{answers("A", .75)}, verdict{join: 0, p: .75}, 1},
		"just before, near its own cut":    {[]candidate{near}, []answer{answers("A", .72), answers("A", .60), answers("A", .64)}, verdict{join: -1, p: .64, links: []link{{0, .64}}}, 3},
		"0.50 links":                       {[]candidate{open}, []answer{answers("A", .50)}, verdict{join: -1, p: .50, links: []link{{0, .50}}}, 1},
		"under 0.50 is nothing":            {[]candidate{open}, []answer{answers("A", .49)}, verdict{join: -1, p: .49}, 1},
		"new, though one looks likely":     {[]candidate{open}, []answer{answers("new", .90)}, verdict{join: -1, p: .90, links: []link{{0, .90}}}, 1},
		"new, and nothing is likely":       {[]candidate{open}, []answer{answers("new", .20)}, verdict{join: -1, p: .20}, 1},
		"a choice nobody offered is new":   {[]candidate{open}, []answer{answers("Z", .10)}, verdict{join: -1, p: .10}, 1},
		"every other at 0.86 is linked":    {[]candidate{open, other}, []answer{answers("A", .97, .86)}, verdict{join: 0, p: .97, links: []link{{1, .86}}}, 1},
		"another at 0.85 is not":           {[]candidate{open, other}, []answer{answers("A", .97, .85)}, verdict{join: 0, p: .97}, 1},
		"only the chosen one's P joins":    {[]candidate{open, other}, []answer{answers("B", .99, .60)}, verdict{join: -1, p: .60, links: []link{{0, .99}, {1, .60}}}, 1},
		"link only never joins, asks once": {[]candidate{only}, []answer{answers("A", .85)}, verdict{join: -1, p: .85, links: []link{{0, .85}}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 1
			got := Tuned.settle(tc.cands, tc.asks[0], func() []answer { asked = len(tc.asks); return tc.asks[1:] })
			if !reflect.DeepEqual(got, tc.want) || asked != tc.asked {
				t.Fatalf("got %+v after %d asks, want %+v after %d", got, asked, tc.want, tc.asked)
			}
		})
	}
}

// An extra vote that fails leaves two, or one: the lower middle counts, so an
// outage never makes a join easier.
func TestMedianOfWhatCame(t *testing.T) {
	c := []candidate{{item: "a"}}
	if got := Tuned.settle(c, answers("A", .85), func() []answer { return []answer{answers("A", .81)} }); got.join != -1 {
		t.Fatalf("two votes took the higher: %+v", got)
	}
	if got := Tuned.settle(c, answers("A", .85), func() []answer { return nil }); got.join != 0 {
		t.Fatalf("one vote should stand: %+v", got)
	}
}

func TestTheNumbersAreTheReports(t *testing.T) {
	want := Policy{Shortlist: 12, Join: .84, JoinJustBefore: .70, JustBefore: 2 * time.Minute, Near: .04, LinkOthers: .86,
		Link: .50, Reopen: .60, QuoteFact: 6 * time.Hour, Idle: 72 * time.Hour, CloseAfterMessages: 12, CloseAfterQuiet: 4 * time.Hour}
	if Tuned != want {
		t.Fatalf("got %+v\nwant %+v", Tuned, want)
	}
}
