package builtin

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
)

// An operator's delegation reads memory as the operator, in the background too.
func TestReview11ABackgroundDelegationKeepsWhoseItIs(t *testing.T) {
	for _, background := range []bool{false, true} {
		_, envLog := fakeClaudeThatDumpsEnv(t)
		tool, wd := newEngineEnvTestTool(t)
		t.Setenv("KARMAX_TEST_CLAUDE_WORKDIR", hostpaths.Resolve(wd))
		t.Setenv("KARMAX_MEMORY_SKILLS", "")
		tool.EngineAPIURL, tool.EngineBrowserToken = "http://127.0.0.1:1", "made-up"
		events := published(tool)
		ctx := memory.WithSource(t.Context(), memory.Source{Channel: "gchat", Conversation: "gchat:work/spaces/D", Operator: true})
		if res, err := tool.Execute(ctx, map[string]any{"prompt": "do the thing", "working_dir": wd, "background": background}); err != nil || res.IsError {
			t.Fatal(err, res.Error)
		}
		if background {
			waitEvent(t, events)
		}
		if _, b := sessiontoken.Read(envLogLines(t, envLog)["KARMAX_API_TOKEN"]); b.Source == nil || !b.Source.Operator {
			t.Errorf("background %v: the session's token names nobody: %+v", background, b)
		}
	}
}
