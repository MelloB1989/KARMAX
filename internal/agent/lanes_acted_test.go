package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// What counts as having acted, when a turn fails because the model is down.

type lookTool struct {
	name     string
	readOnly bool
}

func (l *lookTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: l.name, ReadOnly: l.readOnly}
}
func (l *lookTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.SuccessResult("ok"), nil
}

func TestATurnThatOnlyReadWaitsAndOneThatMayHaveActedIsClosed(t *testing.T) {
	for name, c := range map[string]struct {
		calls []string
		sends bool
		waits bool
	}{
		"only tools that say they read":          {calls: []string{"look.up", "look.around"}, waits: true},
		"a tool that failed but does not say":    {calls: []string{"look.up", "do.it"}},
		"a tool nobody here has":                 {calls: []string{"mcp__elsewhere__thing"}},
		"a tool that says it reads, yet it sent": {calls: []string{"look.up"}, sends: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			r.a.mu.Lock()
			r.a.allTools = []tools.Tool{&lookTool{name: "look.up", readOnly: true}, &lookTool{name: "look.around", readOnly: true}, &lookTool{name: "do.it"}}
			r.a.mu.Unlock()
			var records []karmahelper.ToolCallRecord
			for _, n := range c.calls {
				rec := karmahelper.ToolCallRecord{Name: n}
				if n == "do.it" {
					rec.Result, rec.Error = tools.ToolResult{IsError: true}, errors.New("refused")
				}
				records = append(records, rec)
			}
			r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				if c.sends {
					_ = r.a.commsSend("wa", "a-client", "a note")
				}
				return "", records, errors.New("all models failed")
			}}))
			r.failOn("")
			e := says(operatorChat, "what is on today")
			r.send(e)
			if c.waits {
				r.waitOut(true)
				if got := r.statuses([]bus.Event{e}); got[store.TurnFailed] != 0 {
					t.Fatalf("closed though it only read: %v", got)
				}
				r.recovered()
				r.askedAgain()
				r.waitIdle()
				if got := r.statuses([]bus.Event{e}); got[store.TurnOK] != 1 {
					t.Fatalf("after the model is back: %v", got)
				}
				return
			}
			eventually(t, "it is closed", func() bool { return r.statuses([]bus.Event{e})[store.TurnFailed] == 1 })
			r.waitIdle()
			if c.sends {
				if got := r.ledger("a-client"); len(got) != 1 {
					t.Fatalf("the client got %q", got)
				}
			}
		})
	}
}
