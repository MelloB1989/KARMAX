package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Counting must cost a read nothing at the store. A fact the store cut short is
// loaded again from it, once for each such hit, before the read is answered.
func TestReview06CountingAsksTheStoreMore(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	var loads atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method == http.MethodGet && strings.HasPrefix(q.URL.Path, "/v1/memories") {
			loads.Add(1)
		}
		rec := httptest.NewRecorder()
		r.st.ServeHTTP(rec, q)
		body := rec.Body.Bytes()
		if strings.HasPrefix(q.URL.Path, "/v1/retrieve") { // cut as the store cuts to fit its answer
			var got map[string]any
			_ = json.Unmarshal(body, &got)
			for _, m := range got["memories"].([]any) {
				d := m.(map[string]any)
				d["content"] = strings.TrimSpace(d["content"].(string))[:110] + "…"
			}
			body, _ = json.Marshal(got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		_, _ = bytes.NewReader(body).WriteTo(w)
	}))
	t.Cleanup(front.Close)
	r.f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: front.URL, Namespace: "ns", PrimaryLocal: "agent"})
	own := ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now())
	long := "The launch " + strings.Repeat("goes on and on through every room of the house ", 6) + "to the end."
	for _, p := range []string{"facts/a.md", "facts/b.md", "facts/c.md"} {
		r.st.mu.Lock()
		r.st.docs[p] = endDoc{content: "## 2026-12-01 — note\n\n" + long + "\n\n", from: time.Now()}
		r.st.mu.Unlock()
		r.m.recordSource(p, long, own)
	}
	read := func() int32 {
		loads.Store(0)
		got, err := r.m.As(own.Asker()).Search(context.Background(), Query{Text: "launch", TopK: 10})
		if err != nil || len(got) != 3 {
			t.Fatal(len(got), err)
		}
		return loads.Load()
	}
	r.f.UseScopes(ScopesOff)
	off := read()
	r.f.UseScopes(ScopesCount)
	if count := read(); count != off {
		t.Errorf("one read asks the store for %d documents while counting, %d with the switch off", count, off)
	}
}

// The kind of a turn is logged, and its channel is a word of the event's payload.
func TestReview06ACountedLineHoldsAPayloadsWord(t *testing.T) {
	s := SourceOf(bus.WithConversation(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"source": "danasmith", "_webhook": "in"}},
		bus.Conversation{Channel: "danasmith", ID: "x"}))
	if k := s.Asker().kind(); strings.Contains(k, "danasmith") {
		t.Errorf("logged as turns_of %q", k)
	}
}
