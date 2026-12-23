package karmahelper

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

// sourceTool notes who and what each call was for.
type sourceTool struct {
	ccFakeTool
	source memory.Source
	actor  string
}

func (s *sourceTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	s.source, s.actor = memory.SourceFrom(ctx), connectorkit.ActorFrom(ctx)
	return s.ccFakeTool.Execute(ctx, in)
}

func TestATurnsSourceIsNotTheCallersToChoose(t *testing.T) {
	from := memory.ChatSource("slack", "work", "C1", "U1", "m1", time.Unix(1700000000, 0))
	turn := connectorkit.WithActor(memory.WithSource(context.Background(), from), "asker")
	// What a caller of the API can bring along: ?as=, and whatever is in ctx.
	forged := connectorkit.WithActor(memory.WithSource(context.Background(), memory.Internal("me")), "somebody else")
	check := func(t *testing.T, tool *sourceTool) {
		t.Helper()
		if tool.source.Conversation != from.Conversation || tool.source.Person != "U1" || tool.source.Operator || tool.actor != "asker" {
			t.Errorf("source = %+v, actor = %q", tool.source, tool.actor)
		}
	}
	t.Run("in a session", func(t *testing.T) {
		tool := &sourceTool{ccFakeTool: ccFakeTool{name: "memory.ingest"}}
		installRunner(t, func(_ context.Context, ct ClaudeCodeTurn) (string, error) {
			_, err := CallTurnTool(forged, turnFlag.FindStringSubmatch(ct.Prompt)[1], "memory.ingest", map[string]any{"q": "x"})
			return "ok", err
		})
		if _, _, _, err := ccSession("t/source", "x", tool).Chat(turn, "remember this"); err != nil {
			t.Fatal(err)
		}
		check(t, tool)
	})
	t.Run("in a turn opened by hand", func(t *testing.T) {
		tool := &sourceTool{ccFakeTool: ccFakeTool{name: "memory.ingest"}}
		token, done := OpenTurn(turn, []tools.Tool{tool})
		if _, err := CallTurnTool(forged, token, "memory_ingest", map[string]any{"q": "x"}); err != nil {
			t.Fatal(err)
		}
		check(t, tool)
		done()
		if _, err := CallTurnTool(forged, token, "memory_ingest", nil); err != ErrUnknownTurn {
			t.Errorf("after it closed: %v", err)
		}
	})
	t.Run("a turn from nowhere stays so", func(t *testing.T) {
		tool := &sourceTool{ccFakeTool: ccFakeTool{name: "memory.ingest"}}
		token, done := OpenTurn(context.Background(), []tools.Tool{tool})
		defer done()
		if _, err := CallTurnTool(forged, token, "memory.ingest", map[string]any{"q": "x"}); err != nil {
			t.Fatal(err)
		}
		if tool.source.Known() || tool.source.Operator {
			t.Errorf("source = %+v", tool.source)
		}
	})
}
