package tracker

import (
	"bytes"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const issueBody = `{"action":"opened","repository":{"full_name":"MelloB1989/karmax"},
	"sender":{"login":"MelloB1989"},"issue":{"number":7,"title":"tracker events","html_url":"https://x/7"}}`

func deliver(h *Handler, delivery string) int {
	req := httptest.NewRequest("POST", "/hooks/github", bytes.NewReader([]byte(issueBody)))
	req.Header.Set("X-GitHub-Event", "issues")
	if delivery != "" {
		req.Header.Set("X-GitHub-Delivery", delivery)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	return s
}

// An event that could not be recorded must not be acked: a 5xx makes the
// sender retry, where a 200 would lose it.
func TestAnEventThatCannotBeRecordedIsNotAcked(t *testing.T) {
	s := newStore(t)
	h := New(Config{Source: GitHub, AgentID: "nexus"}, bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), zap.NewNop())
	s.Close() // every append now fails
	if code := deliver(h, "d-1"); code < 500 {
		t.Fatalf("an unrecorded event was answered %d, want a 5xx", code)
	}
}

// The sender's retry of one delivery is one event on the bus.
func TestARetriedDeliveryIsOneEvent(t *testing.T) {
	s := newStore(t)
	t.Cleanup(func() { s.Close() })
	h := New(Config{Source: GitHub, AgentID: "nexus"}, bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), zap.NewNop())
	for _, d := range []string{"d-1", "d-1", "d-2"} {
		if code := deliver(h, d); code != 200 {
			t.Fatalf("delivery %s answered %d", d, code)
		}
	}
	evs, err := s.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(EventKind)}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("%d events logged, want 2: the retry of d-1 must be absorbed", len(evs))
	}
}
