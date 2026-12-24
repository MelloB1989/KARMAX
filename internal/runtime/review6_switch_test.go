package runtime

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/webhook/tracker"
)

// Review 6: a tracker webhook, checked against the operator's secret, is stored
// with KARMAX_PEOPLE off and read after a restart with it on. No cause was
// stored, so the turn is nobody's and is not answered.
func TestReview6ASignedWebhookStoredBeforeTheSwitchIsTheOperators(t *testing.T) {
	circle.SetGate(false, nil)
	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := bus.NewLog(db, "", zap.NewNop())
	h := tracker.New(tracker.Config{Source: tracker.Jira, Secret: "s", AgentID: "nexus"}, b, zap.NewNop())
	seen := make(chan bus.Event, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Consume(ctx, "review6", []bus.EventKind{tracker.EventKind}, func(_ context.Context, e bus.Event) error { seen <- e; return nil })
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/t?token=s", strings.NewReader(
		`{"webhookEvent":"jira:issue_updated","issue":{"key":"P-1","fields":{"summary":"x"}}}`)))
	select {
	case evt := <-seen:
		gateOn(t)
		if c := circle.OfEvent(evt, circle.Heard{Source: memory.SourceOf(evt)}); !c.Own() {
			t.Errorf("signed with the operator's secret, stored before the switch, and %q: no turn answers it", c.Kind)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no event: %d %s", w.Code, w.Body)
	}
}
