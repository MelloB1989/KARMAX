package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func (f *fake) WorkNote(_ context.Context, agent, task, id, text string, _ time.Time) error {
	f.calls = append(f.calls, fmt.Sprintf("worknote %q %q %q", agent, task, text))
	return nil
}

func (f *fake) PackCount(since time.Time) (ledger.PackCount, error) {
	return ledger.PackCount{Since: since, Tasks: 326, Packs: 15}, nil
}

func TestWorkRoutesAreTheOperatorsSides(t *testing.T) {
	f := &fake{}
	h := Handler(f, Tokens{Full: "full", Relay: "relay"}, nil)
	if rec := do(t, h, "POST", "/v1/work/note", "full", `{"task":"T1","text":"half way"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := f.calls[len(f.calls)-1]; got != `worknote "" "T1" "half way"` {
		t.Errorf("call %s", got)
	}
	n := len(f.calls)
	if rec := do(t, h, "POST", "/v1/work/note", "full", `{"text":"x"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("no task: %d", rec.Code)
	}
	// An agent that does not prove who it is notes nothing.
	if rec := do(t, h, "POST", "/v1/work/note", "relay", `{"task":"T1","text":"x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("an unproven agent: %d", rec.Code)
	}
	for _, c := range f.calls[n:] {
		if strings.HasPrefix(c, "worknote") {
			t.Errorf("reached fleetd: %s", c)
		}
	}
	rec := do(t, h, "GET", "/v1/memory/packs?since=2026-01-02T15:04:05Z", "full", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"packs":15`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/v1/memory/packs?since=2026-01-02T15:04:05Z", "relay", ""); rec.Code != http.StatusForbidden {
		t.Errorf("an agent counts the operator's tasks: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/v1/memory/packs?since=yesterday", "full", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("a bad time: %d", rec.Code)
	}
}
