package connectors

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

type review4Connector struct{ hookedConnector }

func (review4Connector) Sources() []connectorkit.EventSource {
	return []connectorkit.EventSource{{ID: "webhook", Kind: connectorkit.SourceWebhook, EventKind: "hooked.event", Path: "/connectors/hooked",
		Verify: func(_ connectorkit.Credentials, h map[string]string, _ []byte) bool { return true },
		Decode: func(map[string]string, []byte) ([]map[string]any, error) {
			return []map[string]any{{"kind": "hooked.pr.opened", "title": "x"}}, nil
		}}}
}

// Review 4: a delivery whose signature the connector checked does not say so
// and has a kind on no list: a recipe on it may ask no model.
func TestReview4AVerifiedConnectorDeliveryIsTheOperators(t *testing.T) {
	circle.SetGate(true, nil) // an event says its cause only with people on
	t.Cleanup(func() { circle.SetGate(false, nil) })
	h, db := hostWithStore(t)
	h.bus = bus.NewLog(db, "", zap.NewNop())
	h.Register(review4Connector{})
	if err := h.store.SaveCredential(storeCredential("hooked")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := make(chan bus.Event, 1)
	h.bus.Consume(ctx, "review4", []bus.EventKind{"hooked.pr.opened"}, func(_ context.Context, e bus.Event) error { seen <- e; return nil })
	mux := http.NewServeMux()
	h.MountWebhooks(func(p string, f http.HandlerFunc) { mux.HandleFunc(p, f) })
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/connectors/hooked", strings.NewReader("{}")))
	select {
	case evt := <-seen:
		if c := circle.OfEvent(evt, circle.Heard{Source: memory.SourceOf(evt)}); !c.Own() {
			t.Errorf("a verified delivery is %q", c.Kind)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no event: %d %s", w.Code, w.Body)
	}
}
