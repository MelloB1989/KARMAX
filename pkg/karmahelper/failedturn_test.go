package karmahelper

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

// senderTool is a tool that sends as the operator.
type senderTool struct{ *fakeTool }

func (senderTool) RecordSentWith(tools.SentRecorder) {}

// A model call that fails after a tool sent something is over: another try, on
// this model or the next, would start the turn from its beginning and send it
// again. What ran is returned with the failure.
func TestATurnThatSentIsNotTriedAgain(t *testing.T) {
	for name, tool := range map[string]tools.Tool{
		"comms.send":               &fakeTool{name: "comms.send", res: tools.SuccessResult("sent")},
		"a tool that acts as them": senderTool{&fakeTool{name: "mail.send", res: tools.SuccessResult("sent")}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaudeFake(t)
			wire := strings.ReplaceAll(tool.Manifest().Name, ".", "_")
			for range 6 {
				f.replies = append(f.replies, calls("", wire, `{"content":"the invoice"}`), refuses(503, "overloaded"))
			}
			cfg := f.cfg()
			cfg.FallbackModels = []FallbackModel{{Provider: "anthropic", Model: "claude-other"}}
			_, recs, _, err := NewSession(cfg, []tools.Tool{tool}).Chat(context.Background(), "send the invoice")
			if err == nil {
				t.Fatal("the turn did not fail")
			}
			if len(recs) != 1 || recs[0].Name != tool.Manifest().Name {
				t.Errorf("what it did came back as %+v", recs)
			}
		})
	}
}

// One that only looked something up, or whose send was refused, is tried again
// as before, and still says what ran when every try failed.
func TestATurnThatSentNothingIsTriedAgain(t *testing.T) {
	for name, tool := range map[string]*fakeTool{
		"a lookup":       {name: "memory.lookup", res: tools.SuccessResult("Thursday")},
		"a refused send": {name: "comms.send", res: tools.ErrorResult(errors.New("no such chat"))},
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaudeFake(t)
			wire := strings.ReplaceAll(tool.name, ".", "_")
			f.replies = append(f.replies, calls("", wire, `{"q":"x"}`), refuses(503, "overloaded"), says("Thursday."))
			out, _, _, err := NewSession(f.cfg(), []tools.Tool{tool}).Chat(context.Background(), "when")
			if err != nil || out != "Thursday." {
				t.Fatalf("%q, %v", out, err)
			}
			for range 4 {
				f.replies = append(f.replies, calls("", wire, `{"q":"x"}`), refuses(503, "overloaded"))
			}
			if _, recs, _, err := NewSession(f.cfg(), []tools.Tool{tool}).Chat(context.Background(), "when"); err == nil || len(recs) == 0 {
				t.Fatalf("failed with %v, having run %+v", err, recs)
			}
		})
	}
}

// The same for a turn on Claude Code with tools of its own.
func TestAFailedClaudeCodeTurnReturnsWhatItRan(t *testing.T) {
	tool := &ccFakeTool{name: "comms.send"}
	installRunner(t, func(ctx context.Context, ct ClaudeCodeTurn) (string, error) {
		_, _ = CallTurnTool(ctx, turnFlag.FindStringSubmatch(ct.Prompt)[1], "comms.send", map[string]any{"q": "x"})
		return "", errors.New("it exited")
	})
	if _, recs, _, err := ccSession("t/failed", "x", tool).Chat(context.Background(), "send it"); err == nil || len(recs) != 1 {
		t.Fatalf("%v, %+v", err, recs)
	}
}
