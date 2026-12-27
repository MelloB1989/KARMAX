package memroute

import (
	"math"
	"slices"
	"testing"
)

func p(v float64) *float64 { return &v }

func sure() Answers {
	return Answers{Audience: map[string]float64{OptOrganisation: .99}, Private: p(.01), Confided: p(.01)}
}

var open = Place{Open: true, Boundary: "example", Writer: "ram"}

func TestSharedNeedsEveryAnswer(t *testing.T) {
	if d := FromFact(Fact{Place: open}, sure(), Thresholds{}); d.Audience != Shared || d.Boundary != "example" {
		t.Fatalf("a sure general fact went to %+v", d)
	}
	for name, change := range map[string]func(*Fact, *Answers){
		"no answers":        func(_ *Fact, a *Answers) { *a = Answers{} },
		"below threshold":   func(_ *Fact, a *Answers) { a.Audience[OptOrganisation] = .94 },
		"private missing":   func(_ *Fact, a *Answers) { a.Private = nil },
		"private":           func(_ *Fact, a *Answers) { a.Private = p(.2) },
		"confided missing":  func(_ *Fact, a *Answers) { a.Confided = nil },
		"confided":          func(_ *Fact, a *Answers) { a.Confided = p(.9) },
		"not a probability": func(_ *Fact, a *Answers) { a.Private = p(math.NaN()) },
		"above one":         func(_ *Fact, a *Answers) { a.Audience[OptOrganisation] = 99 },
		"direct chat":       func(f *Fact, _ *Answers) { f.Place.Open = false },
		"no shared section": func(f *Fact, _ *Answers) { f.Place.Boundary = "" },
		"secret":            func(f *Fact, _ *Answers) { f.Secret = true },
	} {
		f, a := Fact{Place: open}, sure()
		change(&f, &a)
		if d := FromFact(f, a, Thresholds{}); d.Audience == Shared {
			t.Errorf("%s: shared: %+v", name, d)
		}
	}
}

func TestDirectChatIsOnlySuggested(t *testing.T) {
	d := FromFact(Fact{Place: Place{Boundary: "example", Writer: "ram"}}, sure(), Thresholds{})
	if !d.Suggested || d.Audience != Members || !slices.Equal(d.Members, []string{"ram"}) {
		t.Fatalf("got %+v", d)
	}
}

func TestOnlyCandidatesAreAdded(t *testing.T) {
	a := Answers{Audience: map[string]float64{OptPeople: .97}, People: map[string]float64{"sita": .95, "hari": .6, "invented": 1}}
	d := FromFact(Fact{Place: open, Candidates: []string{"sita", "hari"}}, a, Thresholds{})
	if d.Audience != Members || !slices.Equal(d.Members, []string{"sita"}) {
		t.Fatalf("got %+v", d)
	}
}

func TestUnsureGoesToTheOperatorsWithoutAWriter(t *testing.T) {
	if d := FromFact(Fact{Place: Place{Open: true, Boundary: "example"}}, Answers{}, Thresholds{}); d.Audience != Operators || !d.Unsure {
		t.Fatalf("got %+v", d)
	}
}

func TestSecretBeatsAnOrganisationSource(t *testing.T) {
	f := Fact{Secret: true, Place: Place{Organisation: true, Boundary: "example"}}
	if d, ok := Rule(f); !ok || d.Audience != Nobody {
		t.Fatalf("got %+v", d)
	}
}

func TestAnEventNeverShares(t *testing.T) {
	if d := FromEvent(Fact{Place: open}, sure(), Thresholds{}); d.Audience == Shared {
		t.Fatalf("got %+v", d)
	}
}
