package runtime

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// quietSend is a comms.send that sends nothing.
type quietSend struct{}

func (quietSend) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: "comms.send"} }
func (quietSend) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.SuccessResult("sent"), nil
}

// With lanes on an agent's session has the one kind of session token: the API
// takes it for what it was, and what the session sends is its turn's. The bare
// token, and the token of another session, send for nobody.
func TestASessionsSendBelongsToTheTurnOfItsToken(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "1ns")
	rt := sessionRuntime(t)
	gate := filepath.Join(t.TempDir(), "go")
	script := "#!/bin/bash\n/usr/bin/env > \"$PWD/env\"\nwhile IFS= read -r line; do\n" +
		"  : > \"$PWD/turn\"; while [ ! -e " + gate + " ]; do /usr/bin/sleep 0.05; done\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\ndone\n"
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b := bus.NewLog(rt.store, "test", zap.NewNop())
	rt.bus, rt.agents = b, agent.NewRegistry(b, rt.store, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "a", Name: "A", Provider: "none", Model: "none"}, rt.memory.For("a", ""), []tools.Tool{quietSend{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New("127.0.0.1", 0, madeUpFull, madeUpSession, rt.agents, rt.store, nil, rt.memory, rt.cfg, zap.NewNop())
	srv.SetWorkerToken(madeUpWorker)
	srv.SetSessionSource(rt.turnSource, false)
	srv.SetSessionActor(rt.runActor)
	srv.SetSessionTurn(rt.sessionTurn)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	rt.apiBaseURL = ts.URL
	rt.harness = rt.startHarness()
	t.Cleanup(rt.harness.Shutdown)
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Stop() })
	a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: rt.harness, prompts: map[string]string{}}, "agent:a", "orchestrator", nil))
	if err := a.Send(bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "j", "prompt": "go"})); err != nil {
		t.Fatal(err)
	}

	dir := ""
	for end := time.Now().Add(30 * time.Second); dir == ""; time.Sleep(20 * time.Millisecond) {
		if found, _ := filepath.Glob(filepath.Join(rt.cfg.Harness.WorkdirRoot, "*", "turn")); len(found) > 0 {
			dir = filepath.Dir(found[0])
		} else if time.Now().After(end) {
			t.Fatal("the turn never reached its session")
		}
	}
	shown := ""
	for _, kv := range readEnv(t, dir) {
		if v, ok := strings.CutPrefix(kv, "KARMAX_API_TOKEN="); ok {
			shown = v
		}
	}
	shared, who := sessiontoken.Read(shown)
	if shared == shown || who.Session == "" {
		t.Fatal("the session's token does not say whose it is")
	}
	turn, _ := a.CurrentBatch()
	call := func(token, text string) {
		t.Helper()
		req, _ := http.NewRequest("POST", ts.URL+"/api/tools/comms.send?agent=a", strings.NewReader(`{"channel_id":"wa","target":"dana","content":"`+text+`"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK {
			t.Errorf("%s: %d %s", text, res.StatusCode, body)
		}
	}
	call(shown, "with its token")
	call(shared, "with the bare token")
	call(sessiontoken.ForSession(shared, "another-run"), "with another's token")
	sends, err := rt.store.TurnSends(turn)
	if err != nil || turn == "" || len(sends) != 1 || sends[0].Content != "with its token" {
		t.Errorf("turn %q sent %+v (%v)", turn, sends, err)
	}

	// A session of another circle is found by the key in its token.
	if rt.sessionTurn(sessiontoken.Bearer{Confined: "agent:a"}) == nil {
		t.Error("the turn of a session is not found by its key")
	}
	for name, b := range map[string]sessiontoken.Bearer{"a loop's": {Confined: "loop:a"}, "a key nobody has": {Confined: "agent:a" + harness.ConfinedMark + "x"}, "nobody's": {}} {
		if rt.sessionTurn(b) != nil {
			t.Errorf("%s token has a turn", name)
		}
	}
	from := memory.ChatSource("whatsapp", "main", "dana@example", "dana", "m1", time.Now())
	if _, b := sessiontoken.Read(sessiontoken.ForConfined(shared, from, "agent:a#circle:x")); b.Confined != "agent:a#circle:x" || b.Source == nil || b.Source.Operator {
		t.Errorf("a confined session's token says %+v", b)
	}
}

// With lanes on the agents know of circles before they start: what the last run
// left is sorted by them. Off, nothing is set before the sessions are wired.
func TestAgentsKnowOfCirclesBeforeTheirLanesLoad(t *testing.T) {
	for lanes, want := range map[string]bool{"": false, "0s": false, "1ns": true} {
		t.Setenv("KARMAX_COALESCE", lanes)
		rt := sessionRuntime(t)
		b := bus.NewLog(rt.store, "test", zap.NewNop())
		rt.agents, rt.circles = agent.NewRegistry(b, rt.store, zap.NewNop()), &circleHost{}
		a, err := rt.agents.Register(agent.AgentDef{ID: "a", Provider: "none", Model: "none"}, rt.memory.For("a", ""), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		rt.circlesBeforeLanes()
		if got := a.Circles(); got != want {
			t.Errorf("lanes %q: knows of circles %v", lanes, got)
		}
	}
}
