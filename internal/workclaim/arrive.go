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
	// Where it came from and where an answer goes, for the owner: From and
	// Where as others wrote them, Chat and Thread as ids.
	From, Where, Chat, Thread string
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
		if d.o.OneActor && a.Person && it.Owner.Kind != "" {
			// The turn it arrives in is the owner's own: a row names it, so
			// that a second speaker (a loop beside the router) is held back.
			_, _, err := d.routeHas(it.ID, a.Event, a.Log, "the owner's own turn has it", false)
			if err == nil {
				err = d.chatOf(turnKey(a.Event, a.Log), a.Chat)
			}
			if err != nil {
				d.log.Warn("work: who answers could not be written; the turn acts", zap.String("event", a.Event), zap.Error(err))
			}
		}
		return Decision{Role: Works, Epoch: it.Epoch, Owner: it.Owner}
	}
	role := Leaves
	if a.Handler.Kind != "" && (a.Urgent && !(d.o.OneActor && d.atTheWire(it.Owner)) || a.FromOperator || a.Unsure && d.o.OneActor || a.Person && d.mustAnswer(ctx, it, a.What) ||
		a.Person && d.o.OneActor && !d.atTheWire(it.Owner) || a.Person && d.o.OneActor && d.cannotBegin(ctx, it)) {
		role = Answers
	}
	if d.o.OneActor {
		// One stored step says who acts; whoever wrote it first wins.
		var r ActorRow
		if role == Leaves {
			r, err = d.promise(it, a)
		} else {
			if r, _, err = d.routeHas(it.ID, a.Event, a.Log, "it could not wait for "+named(it.Owner), false); err == nil {
				err = d.chatOf(turnKey(a.Event, a.Log), a.Chat)
			}
		}
		if err != nil {
			d.log.Warn("work: who acts on an event could not be written; it goes where it always went", zap.String("event", a.Event), zap.Error(err))
			return today
		}
		role = Answers
		if r.Who == WhoOwner {
			role = Leaves
		}
	}
	m := Message{ID: deliveryID("event", it.ID, a.Event), Kind: Event, Item: it.ID, Event: a.Event, Log: a.Log, Urgent: a.Urgent,
		Say: "Something new came in for work you have.", About: a.What, Not: a.Handler, Unsure: a.Unsure, Others: a.Others,
		From: a.From, Where: a.Where, Chat: a.Chat, Thread: a.Thread, Ask: a.Person, Info: d.o.OneActor && role != Leaves}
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
	out := Decision{Role: role, Epoch: it.Epoch, Owner: it.Owner}
	if role == Answers {
		out.Say = named(it.Owner) + " has this work (" + it.ID + ") and was sent this as well. Answer or page if that cannot wait; " +
			"do not do the work, and promise nothing for them."
	}
	return out
}

// mustAnswer: a person waits, and today's route answers rather than the
// owner. With one actor and no Judge the owner has Options.AnswerWait.
func (d *Desk) mustAnswer(ctx context.Context, it work.Item, what string) bool {
	if d.o.OneActor && d.o.Judge == nil {
		return false
	}
	return d.cannotWait(ctx, it, what)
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

// atTheWire: an owner whose answers pass KARMAX's send, where it is asked
// who may answer (comms/answer.go); Options.AtTheWire says which. Any other
// can answer by other ways (its own tools, its own container), so it is given
// questions as news only, and today's route answers the person.
func (d *Desk) atTheWire(o work.Owner) bool { return d.o.AtTheWire != nil && d.o.AtTheWire(o) }
