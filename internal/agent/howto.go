package agent

import (
	"context"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
)

// buildHowtoContext is how the work a job or a timer asks for was done before.
// Any other turn may be a question, and gets none.
func (a *Agent) buildHowtoContext(ctx context.Context, evt bus.Event) string {
	if evt.Kind != bus.EventScheduledJob && evt.Kind != bus.EventTimerFired {
		return ""
	}
	return a.memory.HowtoNote(ctx, jobTask(evt.Payload), memory.AskerFrom(ctx))
}

// jobTask is what a job's or a timer's payload asks for.
func jobTask(payload map[string]any) string {
	inner, _ := payload["payload"].(map[string]any)
	for _, p := range []map[string]any{inner, payload} {
		for _, k := range []string{"prompt", "note", "message", "content"} {
			if s, _ := p[k].(string); strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}
