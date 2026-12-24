package circle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
)

// The gate. With KARMAX_PEOPLE=on every call that starts a model or a session
// passes Allow with the turn's context: the harness as it opens a session,
// karmahelper as it calls a model, and the two places that run the claude CLI
// themselves. A context that says no circle is refused there, so a second call,
// a retry or a new caller that forgets to carry one fails instead of running as
// the operator's. TestEveryModelStartPassesTheGate lists those places.

// Reach is what a call lets its model touch.
type Reach int

const (
	// Whole is a session or a call with anything of the operator's in it: a
	// shell, their files, their conversation or their tools.
	Whole Reach = iota
	// Cut is a confined session, or a call with no tools and no history.
	Cut
)

var (
	// ErrNoCircle is a call that did not say whose it is.
	ErrNoCircle = errors.New("this call does not say whom it answers, so it is not made")
	// ErrNotTheirs is another circle's call to what is the operator's.
	ErrNotTheirs = errors.New("this call answers somebody other than the operator, and would reach what is the operator's")
	// ErrCantNow is another circle's turn that no session can take. What they
	// are told of it is CantNow, once; a loop gets the error.
	ErrCantNow = errors.New("no session of another person or group can run now")
)

type gate struct {
	refused func(caller string, c Circle, err error)
}

var theGate atomic.Pointer[gate]

// SetGate turns the gate on or off for the process; refused hears of each call
// it refuses. Off, Allow lets everything through.
func SetGate(on bool, refused func(caller string, c Circle, err error)) {
	bus.SayCauses(on)
	if !on {
		theGate.Store(nil)
		return
	}
	theGate.Store(&gate{refused: refused})
}

// Gated reports whether the gate is on.
func Gated() bool { return theGate.Load() != nil }

// Allow is nil when the turn ctx belongs to may make a call of that reach.
func Allow(ctx context.Context, caller string, reach Reach) error {
	g := theGate.Load()
	if g == nil {
		return nil
	}
	c, ok := From(ctx)
	var err error
	switch {
	case !ok || c.Kind == Unknown:
		err = ErrNoCircle
	case !c.Own() && reach == Whole:
		err = ErrNotTheirs
	default:
		return nil
	}
	if g.refused != nil {
		g.refused(caller, c, err)
	}
	return fmt.Errorf("%s: %w", caller, err)
}

// Proof is why a piece of work is the operator's when no event says so. It is a
// type so that each claim is one of these, and can be found.
type Proof string

const (
	// ByApp: the operator, signed in to the app, the CLI or the API.
	ByApp Proof = "the operator's own app, CLI or API"
	// ByUpkeep: KARMAX's own work over what it stores. It answers nobody.
	ByUpkeep Proof = "KARMAX's own upkeep, which answers nobody"
	// ByLoop: a loop the operator installed, not started by a message.
	ByLoop Proof = "a loop the operator installed, about nobody's message"
	// ByCall: the operator, on a phone call with KARMAX.
	ByCall Proof = "the operator, on the phone"
	// ByTask: a task whose maker was the operator.
	ByTask Proof = "a task the operator's own turn made"
	// ByAnswer: the operator said yes to work that did not say who set it.
	ByAnswer Proof = "the operator's own answer to the list of parked work"
)

// Own says that the work of ctx is the operator's, and why. Work that somebody
// else caused stays theirs: a circle never gets wider.
func Own(ctx context.Context, why Proof) context.Context {
	if why == "" {
		return ctx
	}
	return With(ctx, TheOperator)
}

// payloadCircle is where stored work says whose it is.
const payloadCircle = "karmax_circle"

type stored struct {
	Kind         Kind          `json:"kind"`
	Conversation string        `json:"conversation,omitempty"`
	Source       memory.Source `json:"source,omitzero"`
}

// Carry writes the circle of ctx into the payload of work that runs later, over
// whatever the payload said itself: a model wrote it. With the gate off the
// payload is returned as it is.
func Carry(ctx context.Context, payload map[string]any) map[string]any {
	if _, said := payload[payloadCircle]; !Gated() && !said {
		return payload
	}
	out := maps.Clone(payload)
	if out == nil {
		out = map[string]any{}
	}
	delete(out, payloadCircle)
	if said := Stored(ctx); said != "" {
		out[payloadCircle] = said
	}
	return out
}

// Stored is the circle of ctx for the row of work it makes; "" with the gate off.
func Stored(ctx context.Context) string {
	c, ok := From(ctx)
	if !Gated() || !ok {
		return ""
	}
	return c.Encode()
}

// Encode writes a circle for a row that outlives the turn; Decode reads it.
func (c Circle) Encode() string {
	raw, _ := json.Marshal(stored{Kind: c.Kind, Conversation: c.Conversation, Source: c.Source})
	return string(raw)
}

// Decode is the circle Encode wrote; ok is false for anything else.
func Decode(s string) (c Circle, ok bool) {
	var in stored
	if json.Unmarshal([]byte(s), &in) != nil {
		return Circle{}, false
	}
	switch in.Kind {
	case Operator:
		return TheOperator, true
	case Person, Group:
		in.Source.Operator = false
		return Circle{Kind: in.Kind, Conversation: in.Conversation, Source: in.Source}, in.Conversation != ""
	}
	return Circle{}, false
}

// Carried is the circle Carry wrote, also inside a job's own payload. Only for
// a payload KARMAX wrote itself.
func Carried(payload map[string]any) (Circle, bool) {
	s, ok := payload[payloadCircle].(string)
	if inner, is := payload["payload"].(map[string]any); !ok && is {
		s, _ = inner[payloadCircle].(string)
	}
	return Decode(s)
}

// Heard is what was checked about an event's sender and chat.
type Heard struct {
	// Source is the event's, with Operator set for the operator's own message
	// in a chat of theirs.
	Source memory.Source
	// FromOperator: the operator wrote it, wherever.
	FromOperator bool
	// Direct: the chat is with one person.
	Direct bool
}

// OfEvent is the circle of a turn about evt. This is the list of what proves an
// event the operator's; anything not on it is somebody else's, or nobody's:
//
//   - their own message, checked, in a direct chat (a group never is);
//   - something that reached their own inbox, read by their own sign-in;
//   - a timer or a job that says their turn, a loop of theirs or the config set it;
//   - a webhook on a route of theirs, with a valid signature;
//   - a delegation their own turn started.
func OfEvent(evt bus.Event, h Heard) Circle {
	c := ofEvent(evt, h)
	c.Event = evt.ID
	return c
}

func ofEvent(evt bus.Event, h Heard) Circle {
	nobody := Circle{Kind: Unknown}
	audience, _ := evt.Payload["audience"].(string)
	signed, _ := evt.Payload[bus.PayloadSenderVerified].(bool)
	switch evt.Cause() {
	case bus.CauseOperator:
		return TheOperator
	case bus.CauseNobody, bus.CauseRecord:
		return nobody
	case bus.CauseSource:
		return ofSource(evt, h, audience)
	}
	if _, posted := evt.Payload["_webhook"]; posted {
		// A custom webhook, under whatever kind the operator gave it. The body
		// is its poster's and is merged into the payload, so nothing it says of
		// a source, a chat, an audience or a circle is read.
		if signed {
			return TheOperator
		}
		return nobody
	}
	switch evt.Kind {
	case bus.EventCommsMessage:
		if h.Source.Operator && h.Direct && !shared(audience) {
			return TheOperator
		}
		if h.Direct && audience == "" {
			audience = "dm"
		}
		return ofChat(h.Source, audience, h.FromOperator)
	case bus.EventDelegationDone:
		if c, ok := Carried(evt.Payload); ok {
			return c
		}
		return nobody
	case bus.EventTimerFired, bus.EventScheduledJob:
		if c, ok := Carried(evt.Payload); ok {
			return c
		}
		// One from before circles were kept says at most its maker's source,
		// which is the operator's for a job of the config or of code. Saying
		// nothing proves nothing.
		if h.Source.Operator {
			return TheOperator
		}
		// Set in a turn about the operator's own mail, calendar or GitHub. The
		// thread is no chat that anybody else reads, and it does not prove that
		// the operator set it: nobody's, so it is parked until they say.
		if ownInboxChannel(h.Source.Channel) {
			return nobody
		}
		return ofChat(h.Source, "", false)
	case bus.EventWebhookFired:
		named, _ := evt.Payload["source"].(string)
		if strings.TrimSpace(named) == "" {
			if signed {
				return TheOperator
			}
			return nobody
		}
		return ofSource(evt, h, audience)
	}
	if _, route := evt.Payload["webhook_id"]; route && signed {
		return TheOperator // a route that publishes under a kind of its own
	}
	return nobody
}

// ofSource is the circle of a source's own event: KARMAX fetched it and wrote
// the payload.
func ofSource(evt bus.Event, h Heard, audience string) Circle {
	if named, _ := evt.Payload["source"].(string); ownInboxChannel(named) {
		return TheOperator
	}
	return ofChat(h.Source, audience, false)
}

func shared(audience string) bool {
	switch strings.ToLower(strings.TrimSpace(audience)) {
	case "group", "public":
		return true
	}
	return false
}

type askingKey struct{}

// Asking marks a call whose caller reads the answer itself (a loop): when no
// session can run it gets ErrCantNow, and nobody counts as told.
func Asking(ctx context.Context) context.Context { return context.WithValue(ctx, askingKey{}, true) }

// IsAsking reports whether ctx is one of those.
func IsAsking(ctx context.Context) bool { on, _ := ctx.Value(askingKey{}).(bool); return on }

// Told remembers who was given the fixed words, so that an outage is said to
// each person or group once and not for every message.
type Told struct {
	mu  sync.Mutex
	who map[string]bool
}

// First reports whether c has not been told yet, and that they are now.
func (t *Told) First(c Circle) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.who[c.Key()] {
		return false
	}
	if t.who == nil {
		t.who = map[string]bool{}
	}
	t.who[c.Key()] = true
	return true
}

// Over is the end of the outage: the next one is said again.
func (t *Told) Over() {
	t.mu.Lock()
	t.who = nil
	t.mu.Unlock()
}
