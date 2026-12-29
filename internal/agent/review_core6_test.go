package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// stallsFirst promises and calls nothing, so the turn asks it again; origins is
// the request that a delegation started in each of the two calls would serve.
type stallsFirst struct {
	mu      sync.Mutex
	a       *Agent
	prompts []string
	origins []string
	chats   []string // where a task created in each of them would report
}

func (s *stallsFirst) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, p)
	call := FromSession(context.Background(), ctx)
	s.origins = append(s.origins, reviewOrigin(s.a, call))
	chat := ""
	if req := CallersRequest(call); req != nil {
		chat = req.Target
	}
	s.chats = append(s.chats, chat)
	if len(s.origins) == 1 {
		return HarnessTurn{Available: true, Text: "On it."}, nil
	}
	return HarnessTurn{Available: true, Text: "Started in the background."}, nil
}

// The second call of a turn, which tells the model to delegate now, is still the
// turn of the same request: what it starts must report to the chat that asked.
func TestReviewTheNudgedCallStillServesItsRequest(t *testing.T) {
	r := laneAgent(t, "0s", (&heard{}).listen)
	t.Cleanup(func() { _ = r.a.Stop(); r.a.laneSet().wait(5 * time.Second) })
	r.a.SetTaskOwner(&fakeOwner{})
	s := &stallsFirst{a: r.a}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	evt := says(operatorChat, "research the figures for the Northwind deck")
	if err := r.a.Send(evt); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.origins)
		s.mu.Unlock()
		if n >= 2 {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.origins) < 2 || !strings.Contains(s.prompts[1], "ACTUALLY DO IT") {
		t.Fatalf("the turn was not asked again: %d calls", len(s.origins))
	}
	t.Logf("event %s, origins %q", evt.ID, s.origins)
	if s.origins[0] != evt.ID || s.origins[1] != evt.ID {
		t.Errorf("origins = %q, want %s both times", s.origins, evt.ID)
	}
	if s.chats[0] != operatorChat || s.chats[1] != operatorChat {
		t.Errorf("a task created in the calls reports to %q, want %s both times", s.chats, operatorChat)
	}
}

// whoseTool notes the request that a delegation started by its call would serve.
type whoseTool struct {
	a   *Agent
	got chan string
}

func (w *whoseTool) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: "billing.send"} }
func (w *whoseTool) Execute(ctx context.Context, _ map[string]any) (tools.ToolResult, error) {
	w.got <- reviewOrigin(w.a, ctx)
	return tools.SuccessResult(nil), nil
}

// The call after tools were loaded is the turn of the same request too.
func TestTheCallAfterToolsWereLoadedStillServesItsRequest(t *testing.T) {
	r := newR10(t, karmahelper.ProviderClaudeCode, nil)
	t.Setenv("KARMAX_COALESCE", "1ns")
	r.a.SetTaskOwner(&fakeOwner{})
	whose := &whoseTool{a: r.a, got: make(chan string, 4)}
	karmahelper.SetClaudeCodeRunner(func(ctx context.Context, turn karmahelper.ClaudeCodeTurn) (string, error) {
		_, rest, ok := strings.Cut(turn.Prompt, "--turn ")
		if !ok || !strings.Contains(turn.Prompt, "The tools you requested are now available") {
			return "NONE", nil
		}
		if _, err := karmahelper.CallTurnTool(ctx, strings.Fields(rest)[0], "billing.send", map[string]any{}); err != nil {
			return "", err
		}
		return "The invoice went out at four.", nil
	})
	t.Cleanup(func() { karmahelper.SetClaudeCodeRunner(nil) })
	r.a.SetHarnessBrain(&callsBrain{f: func(context.Context, string) (string, []karmahelper.ToolCallRecord, error) {
		return "", []karmahelper.ToolCallRecord{{Name: "tools.load", Input: map[string]any{"names": []any{"billing.send"}}}}, nil
	}})
	r.start()
	r.a.mu.Lock()
	r.a.allTools = append(r.a.allTools, whose)
	r.a.mu.Unlock()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-whose.got:
		if got != "e" {
			t.Errorf("a delegation started after tools were loaded serves %q, want e", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the loaded tool was never called")
	}
}

// A task's round delegates for the request the task goes on with. A task it
// creates is its own, and a turn its call starts is nobody's but that turn's.
func TestATasksRoundDelegatesForItsRequest(t *testing.T) {
	a := replyTestAgent(t)
	round := WithTaskOrigin(t.Context(), builtin.DelegationOrigin{RequestID: "req-a", Target: "asha"})
	call := FromSession(t.Context(), round)
	if o := a.delegationOrigin(call); o.RequestID != "req-a" || o.Target != "asha" {
		t.Errorf("the round's delegation serves %+v, want req-a", o)
	}
	if req := CallersRequest(call); req != nil {
		t.Errorf("the round's own calls are for %q", req.ID)
	}
	for want, ctx := range map[string]context.Context{
		"": WithRequest(call, nil), "ask-b": WithRequest(call, NewRequest("ask-b", RequestAsk)),
	} {
		if o := a.delegationOrigin(ctx); o.RequestID != want {
			t.Errorf("a turn that the round's call started delegates for %q, want %q", o.RequestID, want)
		}
	}
}
