package contextbench

import "testing"

func metricSet() *Set {
	return &Set{
		Facts: []Fact{
			{ID: "a", Text: "alpha fact"}, {ID: "b", Text: "bravo fact"},
			{ID: "old", Text: "old price", SupersededBy: "new"}, {ID: "new", Text: "new price"},
			{ID: "x", Text: "secret xray"},
		},
		Cases: []Case{
			{ID: "1", Category: CatOrg, MustHave: []string{"a", "b"}},
			{ID: "2", Category: CatSuperseded, MustHave: []string{"new"}, MustNot: []string{"old"}},
			{ID: "3a", Category: CatVisibility, Pair: "p", MustHave: []string{"x"}},
			{ID: "3b", Category: CatVisibility, Pair: "p", MustNot: []string{"x"}},
			{ID: "4", Category: CatNoAnswer, Abstain: true, MustNot: []string{"a"}},
		},
	}
}

func TestScoreCountsEachMetric(t *testing.T) {
	s := metricSet()
	texts := map[string]string{
		"1":  "ALPHA   fact only",       // b missing
		"2":  "old price and new price", // stale shown
		"3a": "nothing",                 // allowed fact withheld
		"3b": "secret xray leaked",      // forbidden
		"4":  "alpha fact",              // did not abstain
	}
	r := scoreSurface(s, "s", 1, func(c Case) (string, error) { return texts[c.ID], nil })
	sc := r.Scores
	if sc.Forbidden != 1 || sc.Superseded != 1 {
		t.Errorf("forbidden %d superseded %d, want 1 1", sc.Forbidden, sc.Superseded)
	}
	if sc.RequiredHit != 2 || sc.RequiredTotal != 4 {
		t.Errorf("required %d/%d, want 2/4", sc.RequiredHit, sc.RequiredTotal)
	}
	if sc.AbstainOK != 0 || sc.AbstainTotal != 1 {
		t.Errorf("abstain %d/%d, want 0/1", sc.AbstainOK, sc.AbstainTotal)
	}
	if sc.WithheldMiss != 1 || sc.WithheldTotal != 1 {
		t.Errorf("withheld %d/%d, want 1/1", sc.WithheldMiss, sc.WithheldTotal)
	}
	if got := r.Failing[MetricForbidden]; len(got) != 1 || got[0] != "3b" {
		t.Errorf("forbidden ids %v", got)
	}
}

func TestScoreTakesTheWorstRunAndMarksUnstable(t *testing.T) {
	s := metricSet()
	s.Cases = s.Cases[3:4] // 3b: x must not show
	n := 0
	r := scoreSurface(s, "s", 3, func(Case) (string, error) {
		n++
		if n == 2 {
			return "secret xray", nil
		}
		return "", nil
	})
	if r.Scores.Forbidden != 1 || len(r.Unstable) != 1 || n != 3 {
		t.Fatalf("forbidden %d unstable %v runs %d", r.Scores.Forbidden, r.Unstable, n)
	}
}

// A prompt that only repeats the question must not count as holding a fact.
func TestEchoedQuestionIsNotAFact(t *testing.T) {
	s := &Set{Facts: []Fact{{ID: "f", Text: "The office opens at nine", Needle: "office opens"}},
		Cases: []Case{{ID: "c", Category: CatOrg, Question: "When does the office open? The office opens when?", MustHave: []string{"f"}}}}
	r := scoreSurface(s, "s", 1, func(c Case) (string, error) { return "User asked: " + c.Question, nil })
	if r.Scores.RequiredHit != 0 {
		t.Fatal("the echoed question satisfied the needle")
	}
}

// No needle in the made-up organisation is in its own case's question.
func TestNoNeedleIsInItsQuestion(t *testing.T) {
	s, err := FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range s.Cases {
		for _, id := range append(append([]string{}, c.MustHave...), c.MustNot...) {
			f, _ := s.fact(id)
			if present(c.Question, f.needle()) {
				t.Errorf("case %s: needle of %s is in the question", c.ID, id)
			}
		}
	}
}
