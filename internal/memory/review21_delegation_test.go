package memory

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// The turn that hears a delegation's result has another session's words before it.
func TestReview21ADelegationsResultIsOfUnknownOrigin(t *testing.T) {
	evt := bus.NewEvent(bus.EventDelegationDone, "a", map[string]any{"job_id": "j", "output": "zebra is told in private"})
	src := SourceOf(evt)
	ctx := InTurn(WithSource(t.Context(), src), new(Turn))
	t.Logf("source %+v, its own note: origin %v", src, src.AfterTurn(ctx).origin())
	group := ChatSource("whatsapp", "", "1@g.us", "u", "m", evt.Timestamp).AfterTurn(ctx)
	if !group.Apart && !group.Unsure {
		t.Errorf("a group's note after it is the group's own: %+v", group)
	}
}
