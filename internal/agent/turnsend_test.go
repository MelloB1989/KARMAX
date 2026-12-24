package agent

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// A turn's context names the turn, so its sends are recorded under it; a
// context that already names one keeps it.
func TestATurnsContextNamesTheTurn(t *testing.T) {
	ctx := turnScoped(context.Background(), bus.Event{ID: "evt-1"})
	if got := comms.TurnOf(ctx); got != "evt-1" {
		t.Fatalf("turn %q, want evt-1", got)
	}
	if got := comms.TurnOf(turnScoped(ctx, bus.Event{ID: "evt-2"})); got != "evt-1" {
		t.Fatalf("an inner event took the turn over: %q", got)
	}
	if got := comms.TurnOf(turnScoped(context.Background(), bus.Event{})); got != "" {
		t.Fatalf("an event without an id named a turn: %q", got)
	}
}
