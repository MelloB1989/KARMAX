package memory

import "testing"

// Different numbers, dates, versions, amounts or names are never one value;
// the same value written two ways is.
func TestSameValueIsDecidedInCode(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"EUR 43,000", "EUR 43000", true},
		{"2026-04-11", "11 April 2026", true},
		{"April 11, 2026", "2026-04-11", true},
		{"Ilse", "Ilse Varga", true},
		{"Corvid", "Corvid Freight", true},
		{"the corridor by the stairs", "corridor by the stairs", true},
		{"EUR 43,000", "EUR 43,000 to EUR 45,500", false},
		{"version 2.1", "version 2.1.3", false},
		{"dock 4", "dock 4 and dock 5", false},
		{"2026-04-11", "2026-04-18", false},
		{"kiln 2", "kiln 4", false},
		{"Ilse", "Ilse and Pavel", false},
		{"Ilse Varga", "Ilse Brandt", false},
		{"07:00", "07:30", false},
	} {
		if got := sameValue(c.a, c.b); got != c.same {
			t.Errorf("sameValue(%q, %q) = %v", c.a, c.b, got)
		}
		if got := sameValue(c.b, c.a); got != c.same {
			t.Errorf("sameValue(%q, %q) = %v", c.b, c.a, got)
		}
	}
}

// A model that calls a note with another amount the same as one held does not
// keep it from being written.
func TestAnotherAmountIsNeverTheSame(t *testing.T) {
	for _, off := range []Rules{0, RuleDistinctValues} {
		r := newFactsRig(t)
		r.m.facts.off = off
		r.m.reconcile = always(VerdictSame)
		r.hold("facts/projects/tarn.md", "The budget for Tarn is EUR 49,000.", Internal("test"))
		got := r.keep(fact("tarn", "The budget for Tarn is EUR 53,500."))
		if kept := got.State != SaveSame; kept != (off == 0) {
			t.Errorf("off %d: %+v", off, got)
		}
	}
}
