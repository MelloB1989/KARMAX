package agent

import (
	"context"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
)

// SetGuidance installs the picker of a turn's standing rules and skills.
func (a *Agent) SetGuidance(g func(ctx context.Context, evt bus.Event, text string) string) {
	a.mu.Lock()
	a.guidance = g
	a.mu.Unlock()
}

func (a *Agent) buildGuidance(ctx context.Context, evt bus.Event, text string) string {
	a.mu.RLock()
	g := a.guidance
	a.mu.RUnlock()
	if g == nil {
		return ""
	}
	return g(ctx, evt, text)
}

// MemoryManager is the agent's memory, for the runtime's guidance picker.
func (a *Agent) MemoryManager() *memory.Manager { return a.memory }
