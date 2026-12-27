package memroute

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karma/ai/jev"
)

var staff = []Known{
	{"ram", []string{"Ram Example"}}, {"sita", []string{"Sita Example"}},
	{"hari1", []string{"Hari Example"}}, {"hari2", []string{"Hari Example"}},
	{"dev", []string{"देव उदाहरण"}},
}

func TestCandidates(t *testing.T) {
	for _, c := range []struct {
		name, text string
		at         Present
		want       []string
	}{
		{"named in full", "Sita Example leads the launch.", Present{Writer: "ram"}, []string{"ram", "sita"}},
		{"a first name is nobody", "Sita leads the launch.", Present{Writer: "ram"}, []string{"ram"}},
		{"two of one name are nobody", "Hari Example is on leave.", Present{Writer: "ram"}, []string{"ram"}},
		{"part of a longer word", "Sita Examples", Present{}, nil},
		{"another script", "कल देव उदाहरण आएंगे", Present{}, []string{"dev"}},
		{"unknown to the directory", "x", Present{Writer: "stranger", InChat: []string{"ram"}}, []string{"ram"}},
	} {
		if got := Candidates(c.text, c.at, staff); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func fake(audience string, private, confided float64, people ...float64) Asker {
	return func(context.Context, any, jev.Questions) (*jev.Result, error) {
		a := jev.Answers{
			QAudience: {Type: jev.TypeChoice, Choice: audience, Confidence: .99, Probabilities: map[string]float64{audience: .99}},
			QPrivate:  {Type: jev.TypeNoul, Noul: private}, QConfided: {Type: jev.TypeNoul, Noul: confided},
		}
		for i, p := range people {
			a[personQuestion(i)] = jev.Answer{Type: jev.TypeNoul, Noul: p}
		}
		return &jev.Result{Model: "fake", Answers: a}, nil
	}
}

func TestAskFact(t *testing.T) {
	ctx := context.Background()
	f := Fact{Text: "The launch is on Friday.", Place: open, Candidates: []string{"ram", "sita"}}
	if d := AskFact(ctx, fake(OptOrganisation, .01, .01), f, nil, Thresholds{}); d.Audience != Shared {
		t.Errorf("a general fact: %+v", d)
	}
	if d := AskFact(ctx, fake(OptPeople, .9, .9, .1, .95), f, nil, Thresholds{}); !slices.Equal(d.Members, []string{"sita"}) {
		t.Errorf("the second candidate alone: %+v", d)
	}
	down := func(context.Context, any, jev.Questions) (*jev.Result, error) { return nil, errors.New("down") }
	if d := AskFact(ctx, down, f, nil, Thresholds{}); !d.Unsure || !slices.Equal(d.Members, []string{"ram"}) {
		t.Errorf("no answer: %+v", d)
	}
}

func TestASecretIsNeverSent(t *testing.T) {
	ask := func(context.Context, any, jev.Questions) (*jev.Result, error) {
		t.Error("a secret was sent to the model")
		return nil, nil
	}
	if d := AskFact(context.Background(), ask, Fact{Secret: true}, nil, Thresholds{}); d.Audience != Nobody {
		t.Fatalf("got %+v", d)
	}
}

func TestTheModelSeesNamesNotIDs(t *testing.T) {
	b, err := json.Marshal(factState(Fact{Text: "x", Place: open, Candidates: []string{"ram"}}, map[string]string{"ram": "Ram Example"}))
	if err != nil || !strings.Contains(string(b), "Ram Example") || strings.Contains(string(b), `"ram"`) {
		t.Fatalf("%s, %v", b, err)
	}
}
