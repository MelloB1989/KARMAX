package server

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A secret's grants and their ends are the operator's side's to see, an older
// fleetd's events too, which name the task; a lead sees its own project's.
func TestWhoSeesASecretsEvents(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	req := httptest.NewRequest("GET", "/v1/events", nil)
	ctx := context.WithValue(req.Context(), scopeKey{}, lead)
	req = req.WithContext(context.WithValue(ctx, leadKey{}, "shop"))
	for _, c := range []struct {
		kind, detail string
		want         bool
	}{
		{"fleet.secret.grant", `{"secret":"openai","task":"T-shop"}`, false},
		{"fleet.secret.grant", `{"secret":"openai","id":"T-shop"}`, false},
		{"fleet.secret.revoke", `{"secret":"openai","task":"T-shop"}`, false},
		{"fleet.secret.grant", `{"secret":"openai","agent":"agent-01"}`, false},
		{"fleet.secret.put", `{"secret":"openai"}`, false},
		{"fleet.secret.grant", `{"secret":"openai","project":"shop"}`, true},
		{"fleet.secret.grant", `{"secret":"openai","project":"web"}`, false},
		{"fleet.secret.read", `{"secret":"openai","task":"T-shop"}`, true}, // its own agent's
	} {
		for _, agent := range []string{"", sightTasks[0].Agent} {
			if got := newSight(req, f).seesEvent(ledger.Event{Agent: agent, At: at(55), Kind: c.kind, Detail: c.detail}); got != c.want {
				t.Errorf("%s %s of %q: seen %v", c.kind, c.detail, agent, got)
			}
		}
	}
}
