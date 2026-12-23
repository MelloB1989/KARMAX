package karmahelper

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

type sourceSpy struct {
	actorSpy
	from memory.Source
}

func (s *sourceSpy) Execute(ctx context.Context, _ map[string]any) (tools.ToolResult, error) {
	s.from = memory.SourceFrom(ctx)
	return tools.SuccessResult("ok"), nil
}

// The engines hand a tool a context of their own. Where the turn came from
// has to survive that, as who it acts for does, and end with the turn.
func TestWhereATurnCameFromReachesItsTools(t *testing.T) {
	spy := &sourceSpy{}
	rec := &callRecorder{}
	run := func() memory.Source {
		if _, err := execTool(context.Background(), spy, nil, rec, nil); err != nil {
			t.Fatal(err)
		}
		return spy.from
	}
	rec.from(memory.WithSource(context.Background(), memory.Internal("app")))
	if got := run(); got.Channel != "app" || !got.Operator {
		t.Errorf("the tool was told %+v", got)
	}
	rec.from(context.Background()) // the next turn: from nowhere known
	if got := run(); got.Known() || got.Operator {
		t.Errorf("a turn took the last one's source: %+v", got)
	}
}
