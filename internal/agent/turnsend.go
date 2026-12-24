package agent

import (
	"context"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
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

// withSaid gives a turn's sends its id and what the operator said in it, which
// a send made again after a lost one is checked against (comms.askedInWords).
func withSaid(ctx context.Context, said []comms.Said) context.Context {
	if !comms.SendOnce() {
		return ctx
	}
	turn := comms.TurnOf(ctx)
	put := func(c context.Context) context.Context {
		return comms.WithOperatorSaid(comms.WithTurn(c, turn), said)
	}
	return karmahelper.WithCarry(put(ctx), put)
}

// saidByOperator is the operator's own messages among a turn's events: from
// their verified account, in a direct chat, and not a revision of an older one.
func (a *Agent) saidByOperator(events []bus.Event) []comms.Said {
	var out []comms.Said
	for _, e := range events {
		in, ok := comms.InboundFromEvent(e)
		if !ok || e.Kind != bus.EventCommsMessage || !a.FromOperator(e) || in.From.Unverified || in.Audience != comms.AudienceDM ||
			in.Revision.Kind != "" && in.Revision.Kind != comms.RevisionNew {
			continue
		}
		out = append(out, comms.Said{Text: in.Text, At: in.At})
	}
	return out
}

// saidInApp is what the operator asked in the app, when req is that.
func saidInApp(req *Request) []comms.Said {
	if req == nil || req.Kind != RequestChat || !req.Operator {
		return nil
	}
	return []comms.Said{{Text: req.Asked, At: req.Started}}
}
