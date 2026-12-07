package memory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An agentic /v1/retrieve, trimmed from the store's real shape.
const agenticShape = `{
  "namespace": "karmax", "query": "why did the review move?", "mode": "agentic", "model": "a-model", "millis": 4100,
  "answer": "It moved to Friday, after the audit slipped.",
  "trace": [{"type": "tool_use", "tool": "search_memory"}, {"type": "tool_result", "tool": "search_memory"}, {"type": "text", "text": "..."}],
  "memories": [
    {"path": "facts/projects/harbour.md", "tier": "facts", "title": "Harbour review",
     "content": "## 2026-11-02 — review moved\nThe harbour review moved to Friday.", "score": 1,
     "created_at": 1793600000, "occurred_at": "2026-11-02T09:00:00Z"}
  ]
}`

// Asking the store's agent is its own mode of the same endpoint: no ranker is
// named (the store refuses both), and the answer comes with dated memories.
func TestAnswerAsksTheStoresAgent(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Write([]byte(agenticShape))
	}))
	defer srv.Close()

	a, err := backendAt(srv.URL).answer(context.Background(), "why did the review move?", 6)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mode=agentic", "namespace=karmax", "limit=6", "no_provenance=1"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q is missing %s", gotQuery, want)
		}
	}
	if strings.Contains(gotQuery, "rank=") {
		t.Errorf("query %q names a ranker, which the store refuses beside mode=agentic", gotQuery)
	}
	if a.Answer != "It moved to Friday, after the audit slipped." || a.Model != "a-model" || a.Steps != 2 {
		t.Errorf("answered %+v", a)
	}
	if len(a.Sources) != 1 || a.Sources[0].Entry.ID != "facts/projects/harbour.md" || a.Sources[0].Entry.OccurredAt.IsZero() {
		t.Fatalf("sources %+v", a.Sources)
	}
	if !strings.Contains(a.Sources[0].Entry.Content, "## 2026-11-02") {
		t.Errorf("the source lost its dated section: %q", a.Sources[0].Entry.Content)
	}
}

// The agent failing says nothing about the store: the search beside it works,
// and memory must not fall back to the local store over it.
func TestAFailedAnswerLeavesTheStoreHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "mode=agentic") {
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`{"error":{"code":"model_failed","message":"the model did not produce an answer"}}`))
			return
		}
		w.Write([]byte(liveShape))
	}))
	defer srv.Close()

	g := backendAt(srv.URL)
	if _, err := g.search(context.Background(), "Contoso", 5, SearchOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.answer(context.Background(), "why?", 5); err == nil {
		t.Fatal("a refused answer was not an error")
	}
	if ok, why := g.status(); !ok {
		t.Errorf("a failed answer marked the store unhealthy: %s", why)
	}
	// An answer with no text is no answer.
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"mode":"agentic","answer":"  ","memories":[]}`))
	}))
	defer empty.Close()
	if _, err := backendAt(empty.URL).answer(context.Background(), "why?", 5); err == nil {
		t.Error("an empty answer was returned as one")
	}
}

// A memory kept in the local store has no agent to ask.
func TestALocalMemoryHasNoAgent(t *testing.T) {
	if _, err := (&Manager{}).Answer(context.Background(), "why?", 5); err != ErrNoAgent {
		t.Errorf("err = %v, want ErrNoAgent", err)
	}
}
