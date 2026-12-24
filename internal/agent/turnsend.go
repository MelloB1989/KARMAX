package agent

import (
	"context"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// turnScoped marks ctx as the turn for evt, so every send its tools make
// through the comms guard is written down under that turn's id (the event's,
// as the turn journal keys it) and comms.SendsOfTurn can say what it sent.
func turnScoped(ctx context.Context, evt bus.Event) context.Context {
	if evt.ID == "" || comms.TurnOf(ctx) != "" {
		return ctx
	}
	return comms.WithTurn(ctx, evt.ID)
}
