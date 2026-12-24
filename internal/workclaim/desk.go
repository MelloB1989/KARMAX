// Package workclaim makes one owner of a piece of work mean something: others
// need a reason to work on it, what happens to it reaches the owner, and the
// result of an owner who was replaced is not sent.
//
// internal/work keeps who owns an item; this package says what follows. It
// acts only while the record is on and claims are enforced. Otherwise, and
// whenever the record cannot be read or written, every answer is "as today":
// a claim must never lose an event.
package workclaim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Record is the part of work.Service this package needs.
type Record interface {
	work.Reader
	work.Owners
	SetDelivery(ctx context.Context, eventID, delivery string) error
}

// Judge says whether a person waits for an answer that cannot wait for the
// owner of the item.
type Judge func(ctx context.Context, it work.Item, what string) (bool, error)

type Options struct {
	Hands Hands
	Judge Judge // nil: a person who waits cannot wait
	// Handled says who got an event of the log by today's route, no Kind for
	// nobody. With it an arrival without a Handler waits a moment for that to show.
	Handled func(log string) work.Actor
	// Busy says whether a turn the owner was given about the item still
	// runs. News for it then waits, and goes as one when the turn is over;
	// nil: never busy.
	Busy func(to work.Owner, item string) bool
	// OneActor: exactly one of the owner and today's route acts on an event,
	// as one stored row says (see actor.go); false: as before, where both may.
	OneActor bool
	// AtTheWire says which owners answer only through KARMAX's send, where
	// who may answer is asked; nil: none, and questions are today's route's.
	AtTheWire func(work.Owner) bool
	// TakeUp is how long an owner has to take up news that asks nothing, and
	// AnswerWait how long a person who asked waits for the owner's answer;
	// then today's route acts. Zero: 30 and 10 minutes. With AnswerWait set,
	// a person who waits gives the owner that long even without a Judge.
	TakeUp     time.Duration
	AnswerWait time.Duration
	// UrgentWait is how long an owner has for what the screen (reflex) or
	// the source calls urgent; zero: 2 minutes.
	UrgentWait time.Duration
	// SettleWait is how long today's route waits for an event's owner to be
	// known; zero: 6 seconds.
	SettleWait time.Duration
	// BeginWait is how long an owner has to take a question up; one that has
	// not begun by then loses it to today's route. Zero: 1 minute; below
	// zero: no such wait, only AnswerWait (as 4de8e9c2 was).
	BeginWait time.Duration
	// Uptake says what an owner is doing with a question (uptake.go). Nil:
	// nothing is known, and only the clock decides.
	Uptake func(ctx context.Context, it work.Item, delivery string, given time.Time) Uptake
	Now    func() time.Time
	Log        *zap.Logger

	kill func(at string) bool // tests: a crash at a write
}

// Desk is safe for concurrent use.
type Desk struct {
	rec Record
	st  *store.Store
	o   Options
	log *zap.Logger
	// mu lets one message out at a time. A second process is kept out by the
	// row of the delivery.
	mu sync.Mutex
	// next is the earliest a promise may need the sweep (Next), as unix
	// seconds; 0 when none is known. wake is told when it comes sooner.
	next atomic.Int64
	wake chan struct{}
}

// OneActor reports that one stored row says who acts on each event.
func (d *Desk) OneActor() bool { return d != nil && d.o.OneActor }

func New(rec Record, st *store.Store, o Options) *Desk {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	d := &Desk{rec: rec, st: st, o: o, log: o.Log, wake: make(chan struct{}, 1)}
	if d.On() {
		d.lapse() // actor.go: off and on again, nothing old is acted on
	}
	return d
}

// On reports whether claims are enforced.
func (d *Desk) On() bool {
	if d == nil {
		return false
	}
	s := d.rec.Status()
	return s.Mode == work.On && s.Claims
}

// Grant is whether a session may work on an item.
type Grant struct {
	May bool
	// Owns: the item is the session's. Otherwise, with May, it helps.
	Owns bool
	// AsToday: claims are off or the record does not answer, so nobody was asked.
	AsToday bool
	Item    string
	Epoch   int64 // to be carried by the result
	Owner   work.Owner
	Say     string // what the session is to be told; "" when it owns the item
}

// Begin is asked before a session works on an item. A free item becomes the
// session's. One that has an owner needs by.Reason, which is recorded. It may
// be asked again at any time: an owner renews its claim with it.
func (d *Desk) Begin(ctx context.Context, item string, by work.Actor) (Grant, error) {
	if !d.On() {
		return Grant{May: true, AsToday: true, Item: item}, nil
	}
	reason := strings.TrimSpace(by.Reason)
	got, err := d.rec.Claim(ctx, work.Claim{Item: item, By: by})
	if err != nil {
		if rule(err) {
			return Grant{Item: item}, err
		}
		d.log.Warn("work: a claim could not be asked for; the work goes on without it", zap.String("item", item), zap.Error(err))
		return Grant{May: true, AsToday: true, Item: item}, nil
	}
	g := Grant{May: got.Won, Owns: got.Won, Item: got.Item.ID, Epoch: got.Item.Epoch, Owner: got.Item.Owner}
	if got.Won {
		return g, nil
	}
	who := named(got.Item.Owner)
	if by.Epoch != 0 && by.Epoch != got.Item.Epoch {
		return g, fmt.Errorf("%w: %s is with %s now", work.ErrStale, g.Item, who)
	}
	if reason == "" {
		g.Say = fmt.Sprintf("%s has this work (%s). You may answer a person or page about it, but do not do the work. "+
			"If it has to be you, say why: karmax work claim %s --reason \"…\".", who, g.Item, g.Item)
		return g, nil
	}
	if _, err := d.rec.Update(ctx, g.Item, by, work.Change{Help: &work.Helper{Session: by.Session, Role: reason}}); err != nil {
		return g, err
	}
	g.May = true
	g.Say = fmt.Sprintf("%s has this work (%s); you help, and your reason is noted. Do only what the reason says.", who, g.Item)
	return g, nil
}

// Stamp is what a session was given when it began; its results carry it.
type Stamp struct {
	Item string
	By   work.Actor // Epoch 0: from before there were claims, never stale
}

// Fresh says whether a result still comes from the item's owner: nil, or
// work.ErrStale. It is the check before anything is sent.
func (d *Desk) Fresh(ctx context.Context, s Stamp) error {
	if !d.On() || s.Item == "" || s.By.Epoch == 0 {
		return nil
	}
	it, err := d.item(ctx, s.Item)
	if errors.Is(err, work.ErrNotFound) {
		return nil // purged long ago
	}
	if err != nil {
		d.log.Warn("work: a result could not be checked; it goes out", zap.String("item", s.Item), zap.Error(err))
		return nil
	}
	// Once joined, the item counts on from another epoch, so its owner tells.
	if it.Epoch == s.By.Epoch && it.ID == s.Item || owns(it.Owner, s.By) {
		return nil
	}
	return fmt.Errorf("%w: %s is with %s", work.ErrStale, it.ID, named(it.Owner))
}

// item is the item that stands for id now.
func (d *Desk) item(ctx context.Context, id string) (it work.Item, err error) {
	for range 20 {
		if it, err = d.rec.Get(ctx, id); err != nil || it.JoinedInto == "" {
			return it, err
		}
		id = it.JoinedInto
	}
	return it, fmt.Errorf("%w: %s was joined in a circle", work.ErrState, id)
}

func owns(o work.Owner, by work.Actor) bool {
	return o.Kind != "" && o.Kind == by.Kind && (o.Kind == work.Operator || len(o.Sessions) == 0 || slices.Contains(o.Sessions, by.Session))
}

// handles: the orchestrator is one owner, whichever of its turns has the event.
func handles(o work.Owner, by work.Actor) bool {
	return owns(o, by) || o.Kind == work.Orchestrator && by.Kind == work.Orchestrator
}

// named is an owner as a session is told of it.
func named(o work.Owner) string {
	switch o.Kind {
	case "":
		return "nobody"
	case work.Operator:
		return "the operator"
	}
	if len(o.Sessions) == 0 {
		return "the " + string(o.Kind)
	}
	return string(o.Kind) + " " + strings.Join(o.Sessions, ", ")
}

// rule reports an answer of the record, as opposed to a record that fails.
func rule(err error) bool {
	return slices.ContainsFunc([]error{work.ErrNotFound, work.ErrOwned, work.ErrStale, work.ErrBoundary, work.ErrNotSame,
		work.ErrState, work.ErrNotGone, work.ErrInvalid}, func(r error) bool { return errors.Is(err, r) })
}
