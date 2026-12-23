package contextbench

import (
	"context"
)

// Surface is one context builder: what it puts in a prompt for a case.
//
// Build runs the real builder, read only, and returns the text that reached
// the prompt. A builder that cannot be run yet returns ErrSkip, which the
// report shows.
type Surface interface {
	Name() string
	Build(ctx context.Context, w *World, c Case) (string, error)
}

// Surfaces is every surface, in report order.
func Surfaces() []Surface {
	return []Surface{
		OrchestratorSurface{},
		LoopSurface{},
		ChatSurface{},
		TaskSurface{},
		FleetSurface{},
		PackSurface{},
	}
}

// LoopSurface is the recall a loop is given.
type LoopSurface struct{}

func (LoopSurface) Name() string { return "loop" }

// Build skips: the loop's recall is a method of an unexported type in
// internal/runtime, reachable only from inside that package.
func (LoopSurface) Build(context.Context, *World, Case) (string, error) {
	return "", ErrSkip{Reason: "loop recall (internal/runtime loopKit.Recall) is not reachable from outside its package"}
}

// FleetSurface is what fleetd returns to an agent's memory recall.
type FleetSurface struct{}

func (FleetSurface) Name() string { return "fleet" }

// Build skips: fleetd is a separate Go module whose recall is a GitLoom call.
func (FleetSurface) Build(context.Context, *World, Case) (string, error) {
	return "", ErrSkip{Reason: "fleet recall lives in the separate fleet module and reads GitLoom over HTTP"}
}

// PackSurface is the pack a session is given (spec section 6).
type PackSurface struct{}

func (PackSurface) Name() string { return "packs" }

// Build skips until internal/pack exists.
func (PackSurface) Build(context.Context, *World, Case) (string, error) {
	return "", ErrSkip{Reason: "not built yet (internal/pack)"}
}
