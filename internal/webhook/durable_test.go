package webhook

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func logged(t *testing.T, db *store.Store) int {
	t.Helper()
	evs, err := db.RecentLogEvents(store.DefaultWorkspace, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// A sender retrying one delivery (same X-GitHub-Delivery) is one event per
// kind on the bus; a sender with no delivery id is taken at its word.
func TestACustomEndpointAbsorbsARetriedDelivery(t *testing.T) {
	d, db := dispatcher(t)
	endpoint(t, db, store.WebhookEndpoint{Slug: "gh", Enabled: true, EventKind: "gh.push", AgentID: "ocrew"})

	retry := map[string]string{"X-GitHub-Delivery": "72d3162e-cc78-11e3-81ab-4c9367dc0958"}
	for i := 0; i < 2; i++ {
		if w := post(d, "gh", `{"ref":"main"}`, retry); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	if n := logged(t, db); n != 2 {
		t.Fatalf("%d events after a retried delivery, want 2 (the kind and the agent's)", n)
	}
	for i := 0; i < 2; i++ {
		post(d, "gh", `{"ref":"main"}`, nil)
	}
	if n := logged(t, db); n != 6 {
		t.Fatalf("%d events, want 6: deliveries without an id are not deduped", n)
	}
}

func TestTheWebhookServerAbsorbsARetriedDelivery(t *testing.T) {
	_, db := dispatcher(t)
	s := New("", bus.NewLog(db, store.DefaultWorkspace, zap.NewNop()), db, zap.NewNop())
	if err := s.AddRoute(WebhookRoute{Path: "/hooks/ci", AgentID: "ocrew"}); err != nil {
		t.Fatal(err)
	}
	send := func(delivery string) {
		r := httptest.NewRequest("POST", "/hooks/ci", strings.NewReader(`{"ok":true}`))
		if delivery != "" {
			r.Header.Set("X-GitHub-Delivery", delivery)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	send("d-1")
	send("d-1")
	send("d-2")
	if n := logged(t, db); n != 2 {
		t.Fatalf("%d events, want 2: the retry of d-1 must be absorbed", n)
	}
}
