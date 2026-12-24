package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// A member who is only named gets nothing from their own memory once memory
// goes by who asks, and the answer says so.
func TestNamingAMemberSaysTheirMemoryStaysClosed(t *testing.T) {
	srv := newScopeTestServer(t, "full-tok", "")
	srv.mem = memory.NewFactory(t.TempDir(), srv.store, zap.NewNop())
	t.Cleanup(srv.mem.StopAll)
	defer func(was func(context.Context, *agent.Agent, string, map[string]any) (tools.ToolResult, error)) {
		executeAgentTool = was
	}(executeAgentTool)
	executeAgentTool = func(context.Context, *agent.Agent, string, map[string]any) (tools.ToolResult, error) {
		return tools.SuccessResult("pong"), nil
	}
	call := func(as string) string {
		r := httptest.NewRequest(http.MethodPost, "/api/tools/ping.one?as="+as, strings.NewReader("{}"))
		r.SetPathValue("name", "ping.one")
		r.Header.Set("Authorization", "Bearer full-tok")
		w := httptest.NewRecorder()
		srv.auth(srv.handleCallTool)(w, r)
		return w.Body.String()
	}
	for _, c := range []struct {
		scopes memory.Scoping
		as     string
		want   bool
	}{{memory.ScopesOff, "ana", false}, {memory.ScopesShadow, "ana", false}, {memory.ScopesOn, "ana", true}, {memory.ScopesOn, "", false}} {
		srv.mem.UseScopes(c.scopes)
		if got := call(c.as); strings.Contains(got, "own memory of ana was not opened") != c.want || !strings.Contains(got, `pong`) {
			t.Errorf("scopes %v, as %q: %s", c.scopes, c.as, got)
		}
	}
}
