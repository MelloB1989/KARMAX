package builtin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func howtoInput() map[string]any {
	return map[string]any{"kind": "howto", "name": "Deploy Kestrel", "when": "a change is ready",
		"steps": "1. Run make image\n2. Roll it out", "examples": "ship kestrel\nput the build live\nrelease the new version"}
}

func TestIngestKeepsAHowtoOrSaysWhatItLacks(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	r := writesOn(t, true)
	ctx := memory.WithSource(context.Background(), memory.Internal("app"))
	if out := r.save(t, ctx, howtoInput()); !strings.Contains(out, "How-to stored") {
		t.Errorf("said %q", out)
	}
	in := howtoInput()
	delete(in, "when")
	in["examples"] = []any{"ship kestrel"}
	res, err := r.ingest.Execute(ctx, in)
	if err != nil || !res.IsError || !strings.Contains(res.Error, "when (") || !strings.Contains(res.Error, "2 more") {
		t.Errorf("%v %+v", err, res)
	}
}

func TestIngestIsWhatItWasWithTheSwitchOff(t *testing.T) {
	r := writesOn(t, true)
	t.Setenv("KARMAX_MEMORY_SKILLS", "")
	off := r.ingest.Manifest()
	if strings.Contains(string(off.Parameters)+off.Description, "howto") {
		t.Error("the manifest offers how-tos with the switch off")
	}
	if res, _ := r.ingest.Execute(context.Background(), howtoInput()); !res.IsError {
		t.Errorf("a how-to was taken with the switch off: %+v", res)
	}
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(r.ingest.Manifest().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"kind", "name", "when", "steps", "examples", "content", "category"} {
		if schema.Properties[p] == nil {
			t.Errorf("no %s in the schema", p)
		}
	}
}

func TestADelegationStartsWithTheNoteAndAQuestionDoesNot(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/memories" {
			_, _ = w.Write([]byte(`{"path":"skills/howto/a.md","content":"# Deploy Kestrel\n\n1. Run make image"}`))
			return
		}
		if r.URL.Query().Get("tiers") == "skills" {
			asked = append(asked, r.URL.Query().Get("q"))
			_, _ = w.Write([]byte(`{"memories":[{"path":"skills/howto/deploy-kestrel.md","content":"# Deploy Kestrel\n\n1. Run make image","score":0.9}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"memories":[]}`))
	}))
	defer srv.Close()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	defer f.StopAll()
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	f.UseHowtos(&howto.Recorded{Tasks: map[string]howto.RecordedTask{"deploy kestrel": {Fits: true}}})
	ctx := memory.WithSource(context.Background(), memory.Internal("app"))
	tool := &ClaudeCodeTool{MemoryMgr: f.For("agent", "agent"), Task: "deploy kestrel"}
	if got := tool.memoryContext(ctx, "a long wrapped prompt"); !strings.Contains(got, "how this was done before") || !strings.Contains(got, "Run make image") {
		t.Errorf("no note in:\n%s", got)
	}
	if len(asked) != 1 || asked[0] != "deploy kestrel" {
		t.Errorf("searched for %q, want the task", asked)
	}
	tool.Question = true
	if got := tool.memoryContext(ctx, "x"); strings.Contains(got, "how this was done before") || len(asked) != 1 {
		t.Error("a question was given the note")
	}
}

// The run outlives the turn, and is told only what the turn's asker may see.
func TestABackgroundDelegationAsksAsWhoeverStartedIt(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	bin := t.TempDir()
	log := filepath.Join(bin, "args")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nprintf '%s ' \"$@\" >> "+log+"\necho done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	// Nobody known told it, so it is for the operator's eyes only.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/memories" {
			_, _ = w.Write([]byte(`{"path":"skills/howto/a.md","content":"# Deploy Kestrel\n\n1. Run make image"}`))
			return
		}
		_, _ = w.Write([]byte(`{"memories":[{"path":"skills/howto/a.md","content":"# Deploy Kestrel\n\n1. Run make image","score":0.9}]}`))
	}))
	defer srv.Close()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	defer f.StopAll()
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	f.UseHowtos(&howto.Recorded{Tasks: map[string]howto.RecordedTask{"deploy kestrel": {Fits: true}}})
	for name, c := range map[string]struct {
		from memory.Source
		note bool
	}{
		"the operator": {memory.Internal("app"), true},
		"a chat":       {memory.ChatSource("slack", "work", "C1", "someone", "m1", time.Now()), false},
	} {
		_ = os.Remove(log)
		done := make(chan struct{}, 1)
		tool := &ClaudeCodeTool{Store: db, AgentID: "agent", MemoryMgr: f.For("agent", "agent"), Publish: func(bus.Event) error { done <- struct{}{}; return nil }}
		if _, err := tool.Execute(memory.WithSource(context.Background(), c.from), map[string]any{"prompt": "deploy kestrel", "background": true}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: the delegation did not end", name)
		}
		args, _ := os.ReadFile(log)
		if len(args) == 0 || strings.Contains(string(args), "Run make image") != c.note {
			t.Errorf("%s: note in what was run: %v, want %v (%d bytes)", name, !c.note, c.note, len(args))
		}
	}
}
