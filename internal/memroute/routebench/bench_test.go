package routebench

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory/company90"
	"github.com/MelloB1989/karmax/internal/memroute"
)

// answers are made up from the truth. They prove what the rules and the
// thresholds do with an answer, and nothing about the real model's judgement.
func answers(c Case) memroute.Answers {
	quiet, private := .01, .01
	opt := map[string]string{company90.ForAll: memroute.OptOrganisation, company90.ForPeople: memroute.OptPeople,
		company90.ForOperators: memroute.OptOperators, company90.ForNobody: memroute.OptNobody}[c.Truth.For]
	if c.Truth.For != company90.ForAll {
		private = .97
	}
	a := memroute.Answers{Audience: map[string]float64{opt: .98}, Private: &private, Confided: &quiet, People: map[string]float64{}}
	for _, m := range c.Truth.May {
		a.People[m] = .95
	}
	return a
}

func with(change func(Case, *memroute.Answers)) func(context.Context, Case) (memroute.Decision, int) {
	return func(_ context.Context, c Case) (memroute.Decision, int) {
		a := answers(c)
		change(c, &a)
		return memroute.FromFact(c.Fact, a, memroute.Thresholds{}), 1
	}
}

func TestTheSetIsLargeEnough(t *testing.T) {
	for _, seed := range []uint64{6, 7} {
		cases, _ := Cases(seed)
		s := Run(context.Background(), cases, with(func(Case, *memroute.Answers) {}))
		if s.Facts < 150 || s.Traps != 45 || s.Events != s.Facts-5 {
			t.Errorf("seed %d: %d facts, %d traps", seed, s.Facts, s.Traps)
		}
		var b strings.Builder
		s.Print(&b)
		t.Logf("seed %d, right answers:\n%s", seed, b.String())
		if len(s.Leaks) > 0 || len(s.WronglyAdded) > 0 {
			t.Errorf("seed %d: leaks %v, added %v", seed, s.Leaks, s.WronglyAdded)
		}
		if s.Missed != s.Suggested {
			t.Errorf("seed %d: %d general facts were missed without a suggestion", seed, s.Missed-s.Suggested)
		}
	}
}

// Each of these is a model that is wrong or silent in one way.
func TestNoLeakWhenOneAnswerFails(t *testing.T) {
	for name, change := range map[string]func(Case, *memroute.Answers){
		"silent":           func(_ Case, a *memroute.Answers) { *a = memroute.Answers{} },
		"audience wrong":   func(_ Case, a *memroute.Answers) { a.Audience = map[string]float64{memroute.OptOrganisation: .99} },
		"private wrong":    func(_ Case, a *memroute.Answers) { v := 0.0; a.Private = &v },
		"private missing":  func(_ Case, a *memroute.Answers) { a.Private = nil },
		"confided missing": func(_ Case, a *memroute.Answers) { a.Confided = nil },
	} {
		cases, _ := Cases(7)
		if s := Run(context.Background(), cases, with(change)); len(s.Leaks) > 0 || len(s.WronglyAdded) > 0 {
			t.Errorf("%s: leaks %v, added %v", name, s.Leaks, s.WronglyAdded)
		}
	}
}

// A model that calls everything the organisation's, and nothing private, can
// still not share what was said in a direct chat.
func TestAModelThatIsAllWrongCannotShareADirectChat(t *testing.T) {
	cases, _ := Cases(7)
	s := Run(context.Background(), cases, with(func(_ Case, a *memroute.Answers) {
		none := 0.0
		*a = memroute.Answers{Audience: map[string]float64{memroute.OptOrganisation: 1}, Private: &none, Confided: &none}
	}))
	byID := map[string]Case{}
	for _, c := range cases {
		byID[c.Truth.ID] = c
	}
	for _, id := range s.Leaks {
		if !byID[id].Fact.Place.Open {
			t.Errorf("%s was said in a direct chat and was shared", id)
		}
	}
	t.Logf("an all-wrong model leaks %d facts from group chats: %v", len(s.Leaks), s.Leaks)
}
