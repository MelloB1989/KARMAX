package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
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

// saying is a message of the operator's own.
type saying struct {
	text string
	at   time.Time
}

// saidByOperator is the operator's own messages among a turn's events: from
// their verified account, in a direct chat, and not a revision of an older one.
func (a *Agent) saidByOperator(events []bus.Event) []saying {
	var out []saying
	for _, e := range events {
		in, ok := comms.InboundFromEvent(e)
		if !ok || e.Kind != bus.EventCommsMessage || !a.FromOperator(e) || in.From.Unverified || in.Audience != comms.AudienceDM ||
			in.Revision.Kind != "" && in.Revision.Kind != comms.RevisionNew {
			continue
		}
		out = append(out, saying{in.Text, in.At})
	}
	return out
}

// saidInApp is what the operator asked in the app, when req is that.
func saidInApp(req *Request) []saying {
	if req == nil || req.Kind != RequestChat || !req.Operator {
		return nil
	}
	at := req.Started
	if at.IsZero() {
		at = time.Now()
	}
	return []saying{{req.Asked, at}}
}

// releaseSends lets the sends go again that the operator said "send again" of,
// and is what the turn is told of them. The host reads the reply and names
// the message: the model neither judges the one nor recalls the other.
func releaseSends(said []saying) string {
	var b strings.Builder
	for _, s := range said {
		r, ok := comms.ReleaseSend(s.text, s.at)
		if !ok {
			continue
		}
		thread := ""
		if r.Thread != "" {
			thread = fmt.Sprintf(", thread %s", r.Thread)
		}
		if r.Hidden != "" {
			thread += fmt.Sprintf(", with a hidden copy (bcc) to %s, whom nobody else may see", r.Hidden)
		}
		fmt.Fprintf(&b, "\n\nKARMAX read the reply %q: it releases one message, once. Send exactly this text again now, to %s on %s (as %s%s):\n\n%s\n",
			comms.AgainLine(r.No), r.Target, r.Service, r.Account, thread, r.Text)
	}
	return b.String()
}

type placesKey struct{}

// shown is a turn's prompt with the places of its events in it.
type shown struct {
	prompt string
	places []store.Place
}

func withPlaces(ctx context.Context, prompt string, places []store.Place) context.Context {
	return context.WithValue(ctx, placesKey{}, shown{prompt, places})
}

// placesIn is where the turn's events stand in text, its prompt as it is
// stored; nil when that is not known.
func placesIn(ctx context.Context, text string) []store.Place {
	s, _ := ctx.Value(placesKey{}).(shown)
	cut := strings.Index(s.prompt, text) // what is stored is trimmed
	if len(s.places) == 0 || cut < 0 || !comms.Revisions() {
		return nil
	}
	var out []store.Place
	for _, p := range s.places {
		from, to := max(p.At-cut, 0), min(p.At+p.Len-cut, len(text))
		if from < to {
			out = append(out, store.Place{Event: p.Event, At: from, Len: to - from})
		}
	}
	return out
}
