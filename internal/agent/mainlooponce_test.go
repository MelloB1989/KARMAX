package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// shellTool counts its runs.
type shellTool struct{ runs atomic.Int32 }

func (*shellTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "shell.exec", Description: "runs a command",
		Parameters: []byte(`{"type":"object","properties":{"command":{"type":"string"}}}`)}
}

func (s *shellTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	s.runs.Add(1)
	return tools.SuccessResult("ok"), nil
}

// The model runs a command, which may have sent something, and is then gone.
// The command is not run a second time, on this model or on the next, and the
// failure says it ran.
func TestTheMainLoopRunsATurnsToolsOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "tool_result") {
			w.Header().Set("x-should-retry", "false")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-test","stop_reason":"tool_use",
"content":[{"type":"tool_use","id":"t1","name":"shell_exec","input":{"command":"send the invoice"}}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "k-test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")

	a, shell := replyTestAgent(t), &shellTool{}
	m, err := NewMainModelSession(MainModelConfig{Provider: "anthropic", Model: "claude-test", MaxTokens: 100,
		FallbackModels: []karmahelper.FallbackModel{{Provider: "anthropic", Model: "claude-other"}}},
		[]tools.Tool{shell}, a.store, "a", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	_, ran, err := m.ProcessMessageWithheld(context.Background(), "send the invoice", nil, nil)
	if err == nil {
		t.Fatal("the turn did not fail")
	}
	if n := shell.runs.Load(); n != 1 {
		t.Errorf("the command ran %d times (%v)", n, err)
	}
	if len(ran) != 1 || ran[0].Name != "shell.exec" {
		t.Errorf("what ran came back as %+v", ran)
	}
}
