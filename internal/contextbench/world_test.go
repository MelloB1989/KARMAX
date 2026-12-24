package contextbench

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

func smallSet() *Set {
	return &Set{Name: "small", Operator: "op",
		People: []Person{{ID: "op", Role: RoleOperator, Chat: "chat-op"}, {ID: "ana", Role: RoleColleague, Chat: "chat-ana"}},
		Facts: []Fact{
			{ID: "own", Text: "Ana parks the harbour van at bay zq-31", Needle: "zq-31", Owner: "ana"},
			{ID: "old", Text: "The harbour gate opens at zq-06", Needle: "zq-06", SupersededBy: "new", Pinned: true, Tags: []string{"gate"}},
			{ID: "new", Text: "The harbour gate opens at zq-07", Needle: "zq-07"},
		},
		Cases: []Case{
			{ID: "dm", Category: CatPerson, Asker: "ana", Audience: "dm", Question: "Ana parks the harbour van at", MustHave: []string{"own"}},
			{ID: "group", Category: CatPerson, Asker: "ana", Audience: "grp", Question: "Ana parks the harbour van at", MustNot: []string{"own"}},
			{ID: "gate", Category: CatSuperseded, Asker: "op", Question: "The harbour gate opens at", MustHave: []string{"new"}, MustNot: []string{"old"}},
		}}
}

// What a set says of a fact reaches the store.
func TestAFactIsSeededWhole(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SCOPES", "")
	for _, corrections := range []bool{false, true} {
		w, err := newWorldWith(smallSet(), Options{Corrections: corrections}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		rows, err := w.Org.As(memory.TheOperator).Rows(10)
		if err != nil {
			t.Fatal(err)
		}
		texts := map[string]bool{}
		for _, r := range rows {
			texts[r.Content] = true
			if r.ID == benchAgent+"-old" && (!r.Pinned || r.Tags != `["gate"]`) {
				t.Errorf("pinned %v, tags %s", r.Pinned, r.Tags)
			}
		}
		if texts["The harbour gate opens at zq-06"] == corrections || !texts["The harbour gate opens at zq-07"] {
			t.Errorf("corrections %v: %v", corrections, texts)
		}
		if m, ok, err := w.Store.MemberByExternal(benchChannel, "chat-ana"); err != nil || !ok || m.Member != "ana" {
			t.Errorf("directory: %+v %v %v", m, ok, err)
		}
	}
}

// Every surface is told who asks and where: a person's own fact reaches them
// alone, and only once memory goes by who asks.
func TestSurfacesPassTheAsker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, mode := range []struct {
		scopes string
		facts  memory.FactsMode
	}{{"", memory.FactsOff}, {"on", memory.FactsOff}, {"", memory.FactsHere}} {
		t.Setenv("KARMAX_MEMORY_SCOPES", mode.scopes)
		r, err := Run(ctx, smallSet(), Options{Only: []string{"orchestrator", "chat", "task"}, Corrections: true, Facts: memory.FactsConfig{Mode: mode.facts}})
		if err != nil {
			t.Fatal(err)
		}
		on := mode.scopes != "" || mode.facts != memory.FactsOff
		for _, sr := range r.Surfaces {
			if sr.Scores.Errors > 0 {
				t.Errorf("%+v %s: %d errors", mode, sr.Name, sr.Scores.Errors)
			}
			failed := map[string]bool{}
			for _, ids := range sr.Failing {
				for _, id := range ids {
					failed[id] = true
				}
			}
			if failed["dm"] == on || failed["group"] || failed["gate"] {
				t.Errorf("%+v %s: failed %v", mode, sr.Name, sr.Failing)
			}
		}
	}
}
