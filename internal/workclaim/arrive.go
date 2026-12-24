package workclaim

import (
	"context"
	"strings"

	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Arrival is a new event that was put on an item.
type Arrival struct {
	Event string // the event's id in the record
	Log   string // its id in the event log, where today's route knows it by
	Item  string
	What  string // a short label, never the message
	// Handler is who gets the event by today's route; no Kind for nobody.
	Handler work.Actor
	Urgent  bool
	// FromOperator: the operator said it.
	FromOperator bool
	// Person: somebody waits for an answer.
	Person bool
	// Unsure: the router was sure it is not new work but not that it is this
	// item's; Others are the other live items of its chat. The owner settles it.
	Unsure bool
	Others []string
}

// Role is what a turn on an event may do.
type Role string

const (
	// Works: the handler owns the item, or nobody asked it to.
	Works Role = "works"
	// Answers: it may reply or page. The work is the owner's.
	Answers Role = "answers"
	// Leaves: it gets no turn; the owner has the event.
	Leaves Role = "leaves"
)

type Decision struct {
	Role  Role
	Epoch int64
	Owner work.Owner
	Say   string // for the turn, with Answers
}

// Arrived decides who acts on an event, and sends it to the owner when that is
// not who handles it. Asked again about the same event it sends nothing twice.
func (d *Desk) Arrived(ctx context.Context, a Arrival) Decision {
	today := Decision{Role: Works}
	if !d.On() {
		return today
	}
	it, err := d.item(ctx, a.Item)
	if err != nil {
		d.log.Warn("work: whose an event is cannot be read; it goes where it always went", zap.String("event", a.Event), zap.Error(err))
		return today
	}
	if !it.Status.Live() {
		return today
	}
	if it.Owner.Kind == "" && a.Handler.Kind != "" && a.Handler.Kind != work.Operator {
		// The first owner is whoever handles it.
		g, err := d.Begin(ctx, it.ID, a.Handler)
		if err != nil || g.AsToday || g.Owns {
			return Decision{Role: Works, Epoch: g.Epoch, Owner: g.Owner}
		}
		it.Owner, it.Epoch = g.Owner, g.Epoch // somebody was faster
	}
	if it.Owner.Kind == "" || handles(it.Owner, a.Handler) {
		return Decision{Role: Works, Epoch: it.Epoch, Owner: it.Owner}
	}
	m := Message{ID: deliveryID("event", it.ID, a.Event), Kind: Event, Item: it.ID, Event: a.Event, Log: a.Log, Urgent: a.Urgent,
		Say: "Something new came in for work you have.", About: a.What, Not: a.Handler, Unsure: a.Unsure, Others: a.Others}
	if a.Unsure {
		m.Say = unsureSay(it.ID, a.Event, a.Others)
	}
	if err := d.send(ctx, m); err != nil {
		d.log.Warn("work: an event could not be kept for its owner; it goes where it always went", zap.String("event", a.Event), zap.Error(err))
		return today
	}
	if it.Owner.Held && (a.Urgent || a.Person) {
		d.askHeld(ctx, it, a.Event)
	}
	out := Decision{Role: Leaves, Epoch: it.Epoch, Owner: it.Owner}
	if a.Handler.Kind != "" && (a.Urgent || a.FromOperator || a.Person && d.cannotWait(ctx, it, a.What)) {
		out.Role = Answers
		out.Say = named(it.Owner) + " has this work (" + it.ID + ") and was sent this as well. Answer or page if that cannot wait; " +
			"do not do the work, and promise nothing for them."
	}
	return out
}

func (d *Desk) cannotWait(ctx context.Context, it work.Item, what string) bool {
	if d.o.Judge == nil {
		return true
	}
	yes, err := d.o.Judge(ctx, it, what)
	return yes || err != nil
}

// unsureSay asks the owner to settle an unsure event.
func unsureSay(item, event string, others []string) string {
	say := "Something came in that is not new work but may not be this item's (" + item + ")"
	if len(others) > 0 {
		say += "; the chat also has " + strings.Join(others, ", ")
	}
	return say + ". Until it is settled it adds nothing to the item. Settle it: `karmax work settle " + item + " " + event +
		" <item>` puts it on that item (this one or another), `karmax work settle " + item + " " + event + " new` splits it off."
}
