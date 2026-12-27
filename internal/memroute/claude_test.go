package memroute

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func says(reply string) Judge {
	return func(context.Context, string) (string, error) { return reply, nil }
}

func unsure(private, confided float64) (Fact, Decision) {
	f := Fact{Text: "Halyard ships on 2026-10-29.", Place: open, Candidates: []string{"ram", "sita"}}
	a := Answers{Audience: map[string]float64{OptOrganisation: .7}, Private: p(private), Confided: p(confided)}
	return f, FromFact(f, a, Thresholds{})
}

func TestTheJudgeSharesOnlyUnderTheCeiling(t *testing.T) {
	const share = `{"audience":"shared","reason":"general_work","text":"Halyard ships on 2026-10-29.","kind":"date"}`
	ctx := context.Background()
	f, was := unsure(.01, .01)
	if d := AskJudge(ctx, says(share), f, was, nil, nil, Thresholds{}); d.Audience != Shared || d.Layer != LayerClaude || d.Keep.Kind != "date" {
		t.Fatalf("got %+v", d)
	}
	for name, change := range map[string]func(*Fact, *Decision){
		"private":     func(f *Fact, d *Decision) { *f, *d = unsure(.4, .01) },
		"confided":    func(f *Fact, d *Decision) { *f, *d = unsure(.01, .4) },
		"no answers":  func(f *Fact, d *Decision) { d.Probabilities = nil },
		"direct chat": func(f *Fact, _ *Decision) { f.Place.Open = false },
		"no section":  func(f *Fact, _ *Decision) { f.Place.Boundary = "" },
		"guarded":     func(f *Fact, _ *Decision) { f.Text = "Keep this between us: Halyard slips." },
	} {
		f, was := unsure(.01, .01)
		change(&f, &was)
		if d := AskJudge(ctx, says(share), f, was, nil, nil, Thresholds{}); d.Audience == Shared || !d.Unsure {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestABadReplyChangesNothing(t *testing.T) {
	f, was := unsure(.01, .01)
	for _, reply := range []string{"", "no", `{"audience":"members","members":[3],"reason":"concerns_people"}`,
		`{"audience":"members","members":[],"reason":"concerns_people"}`, `{"audience":"shared","reason":"because Halyard ships"}`, `{"audience":"all","reason":"unclear"}`} {
		if d := AskJudge(context.Background(), says(reply), f, was, nil, nil, Thresholds{}); d.Audience != was.Audience || !d.Unsure {
			t.Errorf("%q: %+v", reply, d)
		}
	}
	down := func(context.Context, string) (string, error) { return "", errors.New("down") }
	if d := AskJudge(context.Background(), down, f, was, nil, nil, Thresholds{}); !d.Unsure {
		t.Errorf("down: %+v", d)
	}
}

func TestTheJudgeNamesCandidatesByNumber(t *testing.T) {
	f, was := unsure(.9, .9)
	d := AskJudge(context.Background(), says("```json\n{\"audience\":\"members\",\"members\":[2],\"reason\":\"concerns_people\"}\n```"), f, was, nil, nil, Thresholds{})
	if d.Audience != Members || !slices.Equal(d.Members, []string{"sita"}) {
		t.Fatalf("got %+v", d)
	}
}

func TestWhatIsSettledIsNotAsked(t *testing.T) {
	never := func(context.Context, string) (string, error) { t.Error("asked"); return "", nil }
	f, _ := unsure(.01, .01)
	AskJudge(context.Background(), never, f, FromFact(f, sure(), Thresholds{}), nil, nil, Thresholds{})
	f.Place.Open = false
	AskJudge(context.Background(), never, f, FromFact(f, sure(), Thresholds{}), nil, nil, Thresholds{})
}

func TestARewritingKeepsNamesAndNumbers(t *testing.T) {
	const was = "Halyard ships on 2026-10-29."
	for now, want := range map[string]string{
		"The project Halyard ships on 2026-10-29.": "The project Halyard ships on 2026-10-29.",
		"Halyard ships soon.":                      was, "It ships on 2026-10-29.": was,
		"Halyard ships on 2026-10-29 for 500.": was, "": was,
	} {
		if k := keepOf(was, now, "", "", 0, 0); k.Text != want {
			t.Errorf("%q gave %q", now, k.Text)
		}
	}
}

func TestTheRecordHoldsNoWordsOfTheFact(t *testing.T) {
	f, was := unsure(.01, .01)
	d := AskJudge(context.Background(), says(`{"audience":"operators","reason":"running_it","text":"Halyard ships on 2026-10-29."}`), f, was, nil, nil, Thresholds{})
	b, err := json.Marshal(d)
	if err != nil || strings.Contains(string(b), "Halyard") {
		t.Fatalf("%s, %v", b, err)
	}
}
