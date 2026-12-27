package memroute

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

func TestReportCountsAndSortsByDistance(t *testing.T) {
	var rows []store.MemoryRouteRow
	for _, org := range []float64{.50, .94, .99} {
		f := Fact{Place: open}
		a := sure()
		a.Audience[OptOrganisation] = org
		row, err := Row(Kept{Mode: "shadow", Was: Operators, At: time.UnixMilli(9)}, FromFact(f, a, Thresholds{}))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	r := Count(rows, Thresholds{}, 2)
	if r.Total != 3 || r.ByAudience["shared"] != 1 || r.ByAudience["members"] != 2 || r.Unsure != 2 || r.Disagree != 3 {
		t.Fatalf("got %+v", r)
	}
	if len(r.Closest) != 2 || r.Closest[0].ID != rows[1].ID || r.Closest[1].ID != rows[2].ID {
		t.Fatalf("closest: %+v", r.Closest)
	}
	var b strings.Builder
	r.Print(&b)
	if !strings.Contains(b.String(), "3 decisions: 3 differ") {
		t.Fatal(b.String())
	}
}

func TestAnswersFromRaw(t *testing.T) {
	a := AnswersFromRaw(map[string]float64{QAudience + ".organisation": .7, QAudience + ".confidence": .9, "risk": 1})
	if len(a.Audience) != 1 || a.Audience[OptOrganisation] != .7 || a.Private != nil {
		t.Fatalf("got %+v", a)
	}
}

func TestExplainShowsLayerReasonAndSource(t *testing.T) {
	row, err := Row(Kept{Mode: "shadow", Handle: "h1", Was: Operators, Source: map[string]string{"channel": "gchat"}, At: time.UnixMilli(9)}, FromFact(Fact{Place: open}, sure(), Thresholds{}))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := Explain(&b, row); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"h1", "shared (example)", "layer:    fact", "audience.organisation", "0.99", "gchat"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in\n%s", want, b.String())
		}
	}
}
