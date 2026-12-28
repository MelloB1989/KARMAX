package runtime

import (
	"context"
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

func TestOnlyASureNoteIsTheOrganisations(t *testing.T) {
	answers := map[string]loopkit.Answer{
		"1": {Choice: "organisation", Probabilities: map[string]float64{"organisation": 0.95}},
		"2": {Choice: "organisation", Probabilities: map[string]float64{"organisation": 0.6}},
		"3": {Choice: "private", Probabilities: map[string]float64{"private": 0.4}},
		"4": {Choice: "everything", Probabilities: map[string]float64{"everything": 1}},
	}
	j := shareJudge{func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return &loopkit.Decision{Answers: answers}, nil
	}}
	got, err := j.Kinds(t.Context(), []string{"a", "b", "c", "d", "e"})
	if want := []memory.NoteKind{memory.KindOrganisation, memory.KindUnsure, memory.KindPrivate, memory.KindUnsure, memory.KindUnsure}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v, want %v", got, err, want)
	}
}
