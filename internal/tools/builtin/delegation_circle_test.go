package builtin

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/circle"
)

// The end of a delegation says whose the turn that started it was, and with
// people off its announcement has nothing new in it.
func TestADelegationKeepsTheCircleOfTheTurnThatStartedIt(t *testing.T) {
	for _, on := range []bool{true, false} {
		fakeClaudeHarness(t)
		tool, wd := newSessionKeyTestTool(t)
		events := published(tool)
		ctx := t.Context()
		if on {
			circle.SetGate(true, nil)
			t.Cleanup(func() { circle.SetGate(false, nil) })
			ctx = circle.Own(ctx, circle.ByApp)
		} else {
			circle.SetGate(false, nil)
		}
		if res, err := tool.Execute(ctx, map[string]any{"prompt": "x", "background": true, "working_dir": wd}); err != nil || res.IsError {
			t.Fatalf("execute: %v %v", err, res.Error)
		}
		evt := waitEvent(t, events)
		if evt.Payload["status"] == "failed" {
			t.Errorf("on %v: the operator's delegation did not run: %v", on, evt.Payload)
		}
		if c, ok := circle.Carried(evt.Payload); ok != on || on && !c.Own() {
			t.Errorf("on %v: %+v, %v", on, c, ok)
		}
	}
}
