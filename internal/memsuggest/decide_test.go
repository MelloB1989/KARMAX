package memsuggest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karma/ai/jev"
)

type cases struct {
	Assistant  string   `json:"assistant"`
	Candidates []Person `json:"candidates"`
	Cases      []struct {
		Name      string `json:"name"`
		Assistant string `json:"assistant"`
		Open      bool   `json:"open"`
		Asked     Asked  `json:"asked"`
		Want      struct {
			Audience string   `json:"audience"`
			People   []string `json:"people"`
		} `json:"want"`
	} `json:"cases"`
}

func readCases(t *testing.T) cases {
	t.Helper()
	b, err := os.ReadFile("testdata/audience-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var c cases
	if err := json.Unmarshal(b, &c); err != nil || len(c.Cases) == 0 {
		t.Fatalf("%d cases, %v", len(c.Cases), err)
	}
	return c
}

func TestTheCases(t *testing.T) {
	all := readCases(t)
	for _, c := range all.Cases {
		s := Setting{Assistant: []string{cmp.Or(c.Assistant, all.Assistant)}, Open: c.Open, Candidates: all.Candidates}
		v := Decide(s, c.Asked)
		if v.Audience != c.Want.Audience || !slices.Equal(v.People, c.Want.People) {
			t.Errorf("%s: %+v, want %+v", c.Name, v, c.Want)
		}
		if early, ok := Settled(s, c.Asked); ok && (early.Audience == ForShared || v.Audience == ForShared) {
			t.Errorf("%s: settled without a model as %+v, decided as %+v", c.Name, early, v)
		}
	}
}

func jevSays(shared, private float64) *jev.Result {
	return &jev.Result{Answers: jev.Answers{
		"aud":     {Type: jev.TypeChoice, Choice: ForShared, Probabilities: map[string]float64{ForShared: shared}},
		"private": {Type: jev.TypeNoul, Noul: private},
	}}
}

func TestTheDecisionModelIsAskedOnceAndOnlyWhenItCouldShare(t *testing.T) {
	calls := 0
	ask := func(_ context.Context, state any, qs jev.Questions) (*jev.Result, error) {
		calls++
		return jevSays(.97, .02), nil
	}
	ctx, open := context.Background(), Setting{Open: true}
	v, p, err := Ask(ctx, ask, open, Asked{Fields: "Fennel ships on Monday."})
	if err != nil || v.Audience != ForShared || calls != 1 || p[ForShared] != .97 || p["private"] != .02 {
		t.Fatalf("%+v %v %v, %d calls", v, p, err, calls)
	}
	for text, s := range map[string]Setting{"The staging password: hunter2hunter2": open, "Ravi has surgery.": open, "Fennel ships on Monday.": {}} {
		if v, _, err := Ask(ctx, ask, s, Asked{Fields: text}); err != nil || v.Audience == ForShared || calls != 1 {
			t.Errorf("%q: %+v %v, %d calls", text, v, err, calls)
		}
	}
}

func TestWithoutAnAnswerThereIsNoVerdict(t *testing.T) {
	a, s := Asked{Fields: "Fennel ships on Monday."}, Setting{Open: true}
	for name, ask := range map[string]Asker{
		"none":   nil,
		"failed": func(context.Context, any, jev.Questions) (*jev.Result, error) { return nil, errors.New("away") },
		"empty":  func(context.Context, any, jev.Questions) (*jev.Result, error) { return &jev.Result{}, nil },
		"no":     func(context.Context, any, jev.Questions) (*jev.Result, error) { return nil, nil },
	} {
		if v, _, err := Ask(context.Background(), ask, s, a); !errors.Is(err, ErrNoAnswer) || v.Audience != "" {
			t.Errorf("%s: %+v %v", name, v, err)
		}
	}
}

func TestAPersonOnlyTheReaderNamedIsNotAskedAbout(t *testing.T) {
	s := Setting{Open: true, Candidates: []Person{{ID: "asha", Name: "Asha Lind", Present: true}, {ID: "ravi", Name: "Ravi Holm", Unsaid: true}}}
	ask := func(_ context.Context, state any, qs jev.Questions) (*jev.Result, error) {
		b, err := json.Marshal(state)
		if _, asked := qs["who_2"]; asked || strings.Contains(string(b), "Ravi") || !strings.Contains(string(b), "Asha Lind") {
			t.Errorf("sent %s with %v", b, qs)
		}
		return jevSays(.97, .02), err
	}
	v, _, err := Ask(context.Background(), ask, s, Asked{Fields: "Fennel ships on Monday.", Reader: &Claim{Audience: ForPeople, For: []int{2}}})
	if err != nil || v.Audience != ForPeople || !slices.Equal(v.People, []string{"ravi"}) {
		t.Errorf("%+v %v", v, err)
	}
}
