package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/tools"
)

// Only the operator's own token may say where a fact came from, for nobody else
// and in no other tool, which might start a turn that says it too.
func TestOnlyTheOwnTokenIsMarkedAsTheOperators(t *testing.T) {
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	ran, own := false, false
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, _ map[string]any) (tools.ToolResult, error) {
		ran, own = true, memory.OwnToken(ctx)
		return tools.SuccessResult("ok"), nil
	}
	srv := newWorkerServer(t)
	srv.SetSessionSource(func(string) memory.Source { return memory.Internal("app") }, false)
	in := map[string]any{"content": "x", "category": "project"}
	for _, c := range []struct {
		name, path, token string
		ran, own          bool
	}{
		{"the own token", "memory.ingest", fullTok, true, true},
		{"the own token, correcting", "memory.correct", fullTok, true, true},
		{"for a member", "memory.ingest?as=dana", fullTok, true, false},
		{"another tool", "claude_code.call", fullTok, true, false},
		{"for a turn", "memory.ingest?turn=t1", fullTok, false, false},
		{"a worker", "memory.ingest", workerTok, true, false},
		{"a worker of the operator's session", "memory.ingest", sessiontoken.ForSession(workerTok, "s-op"), true, false},
		{"a session", "memory.ingest", sessionTok, false, false},
		{"nobody", "memory.ingest", "", false, false},
	} {
		ran, own = false, false
		w, _ := do(t, srv, http.MethodPost, "/api/tools/"+c.path, c.token, in)
		if ran != c.ran || own != c.own {
			t.Errorf("%s: %d, ran %v, own %v; want %v, %v", c.name, w.Code, ran, own, c.ran, c.own)
		}
	}

	open := newScopeTestServer(t, "", "")
	ran, own = false, false
	do(t, open, http.MethodPost, "/api/tools/memory.ingest", "", in)
	if !ran || own {
		t.Errorf("with no token configured: ran %v, own %v; want true, false", ran, own)
	}
}

// A caller that sends in bulk says so, whichever tool of the memory it calls.
func TestABulkCallerIsMarkedAsLowPriority(t *testing.T) {
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	low := false
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, _ string, _ map[string]any) (tools.ToolResult, error) {
		low = memory.LowPriority(ctx)
		return tools.SuccessResult("ok"), nil
	}
	srv := newWorkerServer(t)
	srv.SetSessionSource(func(string) memory.Source { return memory.Internal("app") }, false)
	for path, want := range map[string]bool{
		"memory.ingest?priority=low": true, "memory.correct?priority=low": true, "memory.forget?priority=low": true,
		"memory.forget": false, "memory.forget?priority=high": false,
	} {
		low = false
		if w, _ := do(t, srv, http.MethodPost, "/api/tools/"+path, fullTok, map[string]any{"id": "x"}); w.Code != http.StatusOK || low != want {
			t.Errorf("%s: %d, low %v, want %v", path, w.Code, low, want)
		}
	}
}
