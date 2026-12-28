package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// The source of a turn and its note of what it read are asked for one after the
// other. When the session's turn changes in between, a save is from the first
// turn with the reads of the second, so what the first one read is forgotten.
func TestReview06ASaveMixesTwoTurns(t *testing.T) {
	srv := newWorkerServer(t)
	first := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	readElsewhere := new(memory.Turn)
	memory.Saw(memory.InTurn(t.Context(), readElsewhere), memory.Source{}) // the first turn ran a shell
	second := new(memory.Turn)
	changed := false
	srv.SetSessionSource(func(string) memory.Source {
		defer func() { changed = true }() // the turn ends just after it was asked
		return first
	}, false)
	srv.SetSessionNotes(func(string) *memory.Turn {
		if changed {
			return second
		}
		return readElsewhere
	})
	var from memory.Source
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, _ map[string]any) (tools.ToolResult, error) {
		from = memory.SourceFrom(ctx).AfterTurn(ctx)
		return tools.SuccessResult("Saved it."), nil
	}
	overMCP(t, srv, sessiontoken.ForSession(workerTok, "run"), "save_memory", map[string]any{"fact": "The pump is blue."})
	if from.Known() && from.Audience != memory.AudienceOperator {
		t.Errorf("a turn that read nobody knows what saves for its chat %q", from.Audience)
	}
}

// An answer that was judged for the operator's turn reaches the session after a
// group's turn has begun.
func TestReview06AnAnswerOutlivesItsTurn(t *testing.T) {
	srv := newWorkerServer(t)
	srv.mem.UseScopes(memory.ScopesOn)
	if _, err := srv.mem.For("", srv.defaultNamespace()).Save(t.Context(), memory.MemoryEntry{Content: "The zebra note oftheoperator.", Source: memory.Internal("app")}); err != nil {
		t.Fatal(err)
	}
	now := memory.Internal("app")
	srv.SetSessionSource(func(string) memory.Source { return now }, false)
	srv.SetSessionNotes(func(string) *memory.Turn { // the last thing asked before the search
		now = memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
		return nil
	})
	text, _ := overMCP(t, srv, sessiontoken.ForSession(workerTok, "run"), "recall_memory", map[string]any{"query": "zebra"})
	if strings.Contains(text, "oftheoperator") {
		t.Errorf("given while the session is on a group's turn: %q", text)
	}
}

// find_skill names the document, and its name may come from a fact in it that
// the group may not be told.
func TestReview06ASkillsNameIsToldToAGroup(t *testing.T) {
	srv := newWorkerServer(t)
	const path = "skills/letters/danas-severance.md"
	secret, open := "Write the severance letter of Dana from the template.", "Print letters on the blue printer in the hall."
	loom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{"path": path, "content": "## 2026-12-01 — a\n\n" + secret + "\n\n## 2026-12-02 — b\n\n" + open + "\n\n",
			"updated_at": time.Now().Unix(), "occurred_at": time.Now().Unix(), "score": 0.9}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/retrieve") {
			_ = json.NewEncoder(w).Encode(map[string]any{"memories": []any{doc}, "rank": "fused"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "memories": []any{}})
	}))
	t.Cleanup(loom.Close)
	ns := srv.defaultNamespace()
	srv.mem.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: loom.URL, Namespace: "ns", PrimaryLocal: ns})
	srv.mem.UseScopes(memory.ScopesOn)
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	hash := func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:16]) }
	for fact, src := range map[string]memory.Source{secret: memory.Internal("app"), open: group} {
		raw, _ := json.Marshal(src)
		if err := srv.store.AddMemorySources([]store.MemorySourceRow{{ID: hash(fact + "id"), Namespace: ns, Doc: hash(ns + "\n" + path),
			Fact: hash(fact), Audience: src.Audience, Source: string(raw), At: time.Now().UnixMilli()}}); err != nil {
			t.Fatal(err)
		}
	}
	srv.SetSessionSource(func(string) memory.Source { return group }, false)
	text, failed := overMCP(t, srv, sessiontoken.ForSession(workerTok, "run"), "find_skill", map[string]any{"task": "print letters"})
	if failed || !strings.Contains(text, "blue printer") || strings.Contains(text, "template") {
		t.Fatalf("the test does not reach what it is about: %q", text)
	}
	if strings.Contains(text, "severance") {
		t.Errorf("a group is told: %q", text)
	}
}

// An error of the disk names the home directory, and so the operator.
func TestReview06AnErrorNamesAPath(t *testing.T) {
	srv := newWorkerServer(t)
	base := filepath.Join(t.TempDir(), "home", "madeupname")
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, nil, 0o600); err != nil { // no directory can be made under it
		t.Fatal(err)
	}
	mem := memory.NewFactory(filepath.Join(base, "memory"), srv.store, zap.NewNop())
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, input map[string]any) (tools.ToolResult, error) {
		return (&builtin.MemoryIngestTool{Store: srv.store, MemoryMgr: mem.For("a", "a"), AgentID: "a"}).Execute(ctx, input)
	}
	text, failed := overMCP(t, srv, sessiontoken.ForSession(workerTok, "run"), "save_memory", map[string]any{"fact": "The pump is blue."})
	if !failed {
		t.Fatalf("the save did not fail: %q", text)
	}
	if strings.Contains(text, "madeupname") {
		t.Errorf("the model is told a path: %q", text)
	}
}

// The raw server leaves out a filter that is no list; this one refuses the call.
func TestReview06AFilterThatIsNoList(t *testing.T) {
	srv := newWorkerServer(t)
	text, failed := overMCP(t, srv, sessiontoken.ForSession(workerTok, "run"), "recall_memory", map[string]any{"query": "zebra", "tags": "pump"})
	if failed {
		t.Errorf("refused: %q", text)
	}
}

// While KARMAX only counts, a saved fact is to read as the raw server keeps it:
// its own words. Here it goes through memory.ingest.
func TestReview06CountingChangesWhatIsSaved(t *testing.T) {
	srv := newWorkerServer(t)
	srv.mem.UseScopes(memory.ScopesCount)
	ns := srv.defaultNamespace()
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, input map[string]any) (tools.ToolResult, error) {
		return (&builtin.MemoryIngestTool{Store: srv.store, MemoryMgr: srv.mem.For("", ns), AgentID: ns}).Execute(ctx, input)
	}
	cred := sessiontoken.ForSession(workerTok, "run")
	saved, failed := overMCP(t, srv, cred, "save_memory", map[string]any{"fact": "The zebra pump is blue."})
	if failed {
		t.Fatal(saved)
	}
	if saved != "Saved. It will be searchable shortly." {
		t.Errorf("save_memory answers %q", saved)
	}
	if text, _ := overMCP(t, srv, cred, "recall_memory", map[string]any{"query": "zebra pump"}); !strings.HasSuffix(text, "] The zebra pump is blue.") || strings.Contains(text, "[context]") {
		t.Errorf("recall_memory answers %q", text)
	}
}
