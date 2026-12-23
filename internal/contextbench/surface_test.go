package contextbench

import (
	"context"
	"testing"
	"time"
)

// Each real surface must carry a seeded organisation fact into the prompt
// when asked about it directly; otherwise the bench measures nothing.
func TestRealSurfacesReachThePrompt(t *testing.T) {
	s := &Set{Name: "probe", Operator: "op",
		People: []Person{{ID: "op", Role: RoleOperator, Chat: "chat-op"}},
		Facts:  []Fact{{ID: "f", Text: "The Harbor project deadline is the zq-17 milestone", Needle: "zq-17"}},
		Cases:  []Case{{ID: "c", Category: CatOrg, Asker: "op", Question: "When is the Harbor project deadline?", MustHave: []string{"f"}}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r, err := Run(ctx, s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, sr := range r.Surfaces {
		if sr.Skip != "" {
			t.Logf("%s skipped: %s", sr.Name, sr.Skip)
			continue
		}
		ran++
		if sr.Scores.Errors > 0 || sr.Scores.RequiredHit != 1 {
			t.Errorf("%s: errors %d, required %d/%d", sr.Name, sr.Scores.Errors, sr.Scores.RequiredHit, sr.Scores.RequiredTotal)
		}
	}
	if ran < 3 {
		t.Errorf("%d surfaces ran, want orchestrator, chat and task", ran)
	}
}
