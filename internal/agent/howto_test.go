package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A scheduled turn is work and starts with the note. A message may be a
// question, so it never does.
func TestOnlyAJobsTurnIsGivenTheHowto(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/memories" {
			_, _ = w.Write([]byte(`{"path":"skills/howto/a.md","content":"# Send the digest\n\n1. Collect it"}`))
			return
		}
		if r.URL.Path == "/v1/retrieve" {
			asked = append(asked, r.URL.Query().Get("q"))
		}
		_, _ = w.Write([]byte(`{"memories":[{"path":"skills/howto/a.md","content":"# Send the digest\n\n1. Collect it","score":0.9}]}`))
	}))
	defer srv.Close()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	defer f.StopAll()
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "nexus"})
	f.UseHowtos(&howto.Recorded{Tasks: map[string]howto.RecordedTask{"send the digest": {Fits: true}}})
	a := &Agent{def: AgentDef{ID: "nexus"}, log: zap.NewNop(), memory: f.For("nexus", "nexus")}
	ctx := memory.WithSource(context.Background(), memory.Internal("test"))

	job := bus.Event{Kind: bus.EventScheduledJob, Payload: map[string]any{"payload": map[string]any{"prompt": "send the digest"}}}
	if got := a.buildHowtoContext(ctx, job); !strings.Contains(got, "Collect it") {
		t.Errorf("a job started without the note: %q", got)
	}
	if len(asked) != 1 || asked[0] != "send the digest" {
		t.Errorf("searched for %q", asked)
	}
	msg := bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{"content": "how do we send the digest?"}}
	if got := a.buildHowtoContext(ctx, msg); got != "" || len(asked) != 1 {
		t.Errorf("a message was given the note: %q", got)
	}
}
