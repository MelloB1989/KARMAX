package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/memroute"
)

// fakeRouting is a decision model that is never sure enough at .95, and a
// judge that shares everything. Neither says anything about a real model.
type fakeRouting struct{ asked, judged int }

func (f *fakeRouting) models(judge bool) (memroute.Asker, memroute.Judge, memroute.Thresholds, error) {
	ask := func(context.Context, any, jev.Questions) (*jev.Result, error) {
		f.asked++
		return &jev.Result{Model: "fake", Answers: jev.Answers{
			memroute.QAudience: {Type: jev.TypeChoice, Choice: memroute.OptOrganisation, Confidence: .8, Probabilities: map[string]float64{memroute.OptOrganisation: .8}},
			memroute.QPrivate:  {Type: jev.TypeNoul, Noul: .01}, memroute.QConfided: {Type: jev.TypeNoul, Noul: .01},
		}}, nil
	}
	if !judge {
		return ask, nil, memroute.Thresholds{}, nil
	}
	return ask, func(context.Context, string) (string, error) {
		f.judged++
		return `{"audience":"shared","reason":"general_work"}`, nil
	}, memroute.Thresholds{}, nil
}

func measure(t *testing.T, models routingModels, args ...string) (string, error) {
	t.Helper()
	cmd := memoryRoutingMeasureCmd(models)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func noModels(bool) (memroute.Asker, memroute.Judge, memroute.Thresholds, error) {
	return nil, nil, memroute.Thresholds{}, errors.New("a model was wanted")
}

func section(out, from, to string) string {
	_, out, _ = strings.Cut(out, from)
	out, _, _ = strings.Cut(out, to)
	return out
}

func TestMeasureWithTheJudge(t *testing.T) {
	f := &fakeRouting{}
	file := filepath.Join(t.TempDir(), "run.json")
	out, err := measure(t, f.models, "--live", "--max-calls", "1000", "--judge", "--max-judge-calls", "1000", "--json", file)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if f.asked < 150 || f.judged != f.asked {
		t.Errorf("%d and %d calls", f.asked, f.judged)
	}
	if before := section(out, "before the judge", "after the judge"); !strings.Contains(before, "leaks into shared: 0 ") {
		t.Errorf("before: %s", before)
	}
	if after := section(out, "after the judge", "mistakes:"); after == "" || strings.Contains(after, "leaks into shared: 0 ") {
		t.Errorf("after: %s", after)
	}
	for _, want := range []string{"\nLEAK ", "\nMISSED ", "layer: claude", "audience.organisation=0.800", "| trap: ", "| truth: "} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}

	again, err := measure(t, noModels, "--from", file)
	if err != nil || again != out {
		t.Errorf("the saved run scores differently: %v\n%s", err, again)
	}
	strict, err := measure(t, noModels, "--from", file, "--private", "0.005")
	if err != nil || !strings.Contains(section(strict, "after the judge", "mistakes:"), "leaks into shared: 0 ") {
		t.Errorf("a stricter ceiling did not hold the judge: %v\n%s", err, strict)
	}
	loose, err := measure(t, noModels, "--from", file, "--shared", "0.7")
	if err != nil || strings.Contains(section(loose, "before the judge", "after the judge"), "leaks into shared: 0 ") {
		t.Errorf("a lower threshold changed nothing: %v\n%s", err, loose)
	}
	if _, err := measure(t, f.models, "--live", "--max-calls", "1", "--json", file); !errors.Is(err, os.ErrExist) {
		t.Errorf("an earlier run was written over: %v", err)
	}
}

func TestMeasureKeepsToItsLimits(t *testing.T) {
	f := &fakeRouting{}
	out, err := measure(t, f.models, "--live", "--max-calls", "20", "--judge", "--max-judge-calls", "5")
	if err != nil || f.asked != 20 || f.judged != 5 || !strings.Contains(out, "15 facts were for the judge") {
		t.Errorf("%d and %d calls, %v\n%s", f.asked, f.judged, err, out)
	}
	*f = fakeRouting{}
	if out, err := measure(t, f.models, "--live", "--max-calls", "20"); err != nil || f.judged != 0 || strings.Contains(out, "after the judge") {
		t.Errorf("%d judged, %v\n%s", f.judged, err, out)
	}
}

func TestMeasureAsksNothingUntilTold(t *testing.T) {
	for _, args := range [][]string{{}, {"--live"}, {"--max-calls", "3"}, {"--live", "--max-calls", "3", "--judge"},
		{"--live", "--max-calls", "3", "--max-judge-calls", "3"}, {"--live", "--max-calls", "3", "--shared", ".9"},
		{"--from", "x.json", "--live"}} {
		f := &fakeRouting{}
		if _, err := measure(t, f.models, args...); err == nil || f.asked+f.judged > 0 {
			t.Errorf("%v: %v, %d calls", args, err, f.asked+f.judged)
		}
	}
}

func TestMeasureReportsAJudgeThatFails(t *testing.T) {
	f := &fakeRouting{}
	file := filepath.Join(t.TempDir(), "run.json")
	down := func(bool) (memroute.Asker, memroute.Judge, memroute.Thresholds, error) {
		ask, _, th, err := f.models(true)
		return ask, func(context.Context, string) (string, error) { return "", errors.New("down") }, th, err
	}
	out, err := measure(t, down, "--live", "--max-calls", "4", "--judge", "--max-judge-calls", "4", "--json", file)
	if err == nil || !strings.Contains(out, "4 of the judge (4 without a usable reply)") {
		t.Errorf("%v\n%s", err, out)
	}
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), `"Failed": "down"`) {
		t.Errorf("not saved: %v", err)
	}
}
