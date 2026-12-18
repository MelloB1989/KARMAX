package builtin

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

// A background delegation started from a conversation's session announces
// that session as its origin, so its result is told in the conversation
// that asked for the work, not in whichever session happens to be free.
func TestABackgroundDelegationRemembersTheSessionThatStartedIt(t *testing.T) {
	fakeClaudeHarness(t)
	tool, wd := newSessionKeyTestTool(t)
	events := published(tool)
	const from = "agent:a:conv:gchat:me@example.com/spaces/DM1"
	ctx := tools.WithCallerSession(t.Context(), from)
	res, err := tool.Execute(ctx, map[string]any{"prompt": "Summarise the PR", "background": true, "working_dir": wd})
	if err != nil || res.IsError {
		t.Fatalf("execute: %v %v", err, res.Error)
	}
	evt := waitEvent(t, events)
	if evt.Payload["origin_session"] != from {
		t.Fatalf("origin_session = %v, want %q", evt.Payload["origin_session"], from)
	}

	// Without a caller session (a loop, the API), there is none to name.
	tool2, wd2 := newSessionKeyTestTool(t)
	events2 := published(tool2)
	if _, err := tool2.Execute(t.Context(), map[string]any{"prompt": "x", "background": true, "working_dir": wd2}); err != nil {
		t.Fatal(err)
	}
	if e := waitEvent(t, events2); e.Payload["origin_session"] != nil {
		t.Fatalf("origin_session %v from a call no session made", e.Payload["origin_session"])
	}
}
