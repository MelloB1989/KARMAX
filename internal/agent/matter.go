package agent

import (
	"context"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
)

// A matter the orchestrator owns has a session of its own (runtime's
// workone.go says which events belong in one). The agent only carries the
// matter to the brain in the turn's context, and keeps one turn of a matter
// at a time so its news is taken in order.

type matterKey struct{}

// WithMatter marks ctx as a turn of the work item item.
func WithMatter(ctx context.Context, item string) context.Context {
	return context.WithValue(ctx, matterKey{}, item)
}

// MatterOf is the item WithMatter set; "".
func MatterOf(ctx context.Context) string {
	item, _ := ctx.Value(matterKey{}).(string)
	return item
}

// SetMatterOf gives the agent a way to name the matter an event's turn
// belongs in; "" for the agent's own session.
func (a *Agent) SetMatterOf(f func(context.Context, bus.Event) string) {
	a.mu.Lock()
	a.matterOf = f
	a.mu.Unlock()
}

// matterContext puts a turn in its matter's session when every event of it
// is of one matter, none is the operator's own talk, and none is another
// circle's. leave lets the matter's next turn go.
func (a *Agent) matterContext(ctx context.Context, events []bus.Event) (_ context.Context, leave func()) {
	a.mu.RLock()
	f := a.matterOf
	a.mu.RUnlock()
	if f == nil || len(events) == 0 {
		return ctx, func() {}
	}
	item := ""
	for _, e := range events {
		if a.FromOperator(e) {
			return ctx, func() {}
		}
		if !a.ownMatter(e) {
			return ctx, func() {}
		}
		got := f(ctx, e)
		if got == "" || item != "" && got != item {
			return ctx, func() {}
		}
		item = got
	}
	q := a.matterQueue(item)
	q.enter()
	return WithMatter(ctx, item), func() { a.leaveQueue(item, q) }
}

// ownMatter reports that evt is no other circle's. With KARMAX_PEOPLE off an
// event does not say who caused it (bus.SayCauses), so there its kind and chat
// decide, as they did before events had causes.
func (a *Agent) ownMatter(evt bus.Event) bool {
	if circle.Gated() {
		return a.circleOf(evt).Own()
	}
	ours := false
	switch evt.Kind {
	case bus.EventTimerFired, bus.EventScheduledJob, bus.EventDelegationDone, bus.EventHarnessBackgroundTurn,
		bus.EventAgentMessage, bus.EventSystemCritical:
		ours = true
	case bus.EventWebhookFired:
		_, src := sources.FromBusEvent(evt)
		named, _ := evt.Payload["source"].(string)
		ours = !src && strings.TrimSpace(named) == ""
	}
	audience, _ := evt.Payload["audience"].(string)
	return circle.OfTurn(a.memorySource(evt), audience, false, ours).Own() // never the operator's talk: see matterContext
}

// matterQ is one matter's turns, one at a time, in the order they came. A
// person's question never waits here: it is its circle's turn, never a
// matter's (circleOf), so only news and owners' wake-ups queue.
type matterQ struct {
	mu      sync.Mutex
	busy    bool
	users   int // waiting or in, so an idle queue is dropped
	waiting []chan struct{}
}

var matterQueues = struct {
	sync.Mutex
	m map[string]*matterQ
}{m: map[string]*matterQ{}}

func (a *Agent) matterQueue(item string) *matterQ {
	key := a.Def().ID + "\x00" + item
	matterQueues.Lock()
	defer matterQueues.Unlock()
	q := matterQueues.m[key]
	if q == nil {
		q = &matterQ{}
		matterQueues.m[key] = q
	}
	q.mu.Lock()
	q.users++
	q.mu.Unlock()
	return q
}

// enter waits for the matter's turn.
func (q *matterQ) enter() {
	q.mu.Lock()
	if !q.busy {
		q.busy = true
		q.mu.Unlock()
		return
	}
	w := make(chan struct{})
	q.waiting = append(q.waiting, w)
	q.mu.Unlock()
	<-w
}

// leaveQueue ends a turn, lets the next in, and drops an idle queue.
func (a *Agent) leaveQueue(item string, q *matterQ) {
	q.mu.Lock()
	if len(q.waiting) > 0 {
		next := q.waiting[0]
		q.waiting = q.waiting[1:]
		close(next) // busy stays: the turn passes to it
	} else {
		q.busy = false
	}
	q.users--
	idle := q.users == 0
	q.mu.Unlock()
	if idle {
		key := a.Def().ID + "\x00" + item
		matterQueues.Lock()
		q.mu.Lock()
		if q.users == 0 && matterQueues.m[key] == q {
			delete(matterQueues.m, key)
		}
		q.mu.Unlock()
		matterQueues.Unlock()
	}
}

// matterQueuesLive is how many matters have a queue now (tests).
func matterQueuesLive() int {
	matterQueues.Lock()
	defer matterQueues.Unlock()
	return len(matterQueues.m)
}

// SetWorkNote gives the agent what KARMAX says to a turn about the work an
// event is on: its own words, from its own record, never from the event.
func (a *Agent) SetWorkNote(f func(bus.Event) string) {
	a.mu.Lock()
	a.workNote = f
	a.mu.Unlock()
}

func (a *Agent) workNoteOf(events []bus.Event) string {
	a.mu.RLock()
	f := a.workNote
	a.mu.RUnlock()
	if f == nil {
		return ""
	}
	var out []string
	for _, e := range events {
		if n := strings.TrimSpace(f(e)); n != "" {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "[KARMAX] " + strings.Join(out, "\n[KARMAX] ") + "\n\n"
}

// WorkAnswersKey is the field of an owner's wake-up event that names the
// event it answers (runtime's workone.go).
const WorkAnswersKey = "work_answers"

// SetAnswering marks every turn's sends as answers to its events, for the
// check at the wire (comms/answer.go): an owner's wake-up answers the event
// it names, as the owner; any other turn answers its own events, as today's
// route.
func (a *Agent) SetAnswering(on bool) {
	a.mu.Lock()
	a.answering = on
	a.mu.Unlock()
}

// A send in the turn that loses its context on the way is still known as
// the turn's by its chat, until release (comms.Carry).
func (a *Agent) answeringContext(ctx context.Context, events []bus.Event) (_ context.Context, release func()) {
	a.mu.RLock()
	on := a.answering
	a.mu.RUnlock()
	if !on || len(events) == 0 {
		return ctx, func() {}
	}
	var chats []string
	for _, e := range events {
		chats = append(chats, chatOf(e))
	}
	carry := func(ctx context.Context) (context.Context, func()) { return ctx, comms.Carry(ctx, chats...) }
	var owner, route []string
	for _, e := range events {
		if k, _ := e.Payload[WorkAnswersKey].(string); k != "" {
			owner = append(owner, k)
			continue
		}
		if e.Kind == bus.EventScheduledJob || e.Kind == bus.EventTimerFired {
			continue // a job or a reminder answers nobody
		}
		route = append(route, e.ID)
	}
	turn := "turn:" + events[0].ID
	switch {
	case len(owner) > 0 && len(route) == 0:
		return carry(comms.AnsweringIn(comms.AnsweringFor(ctx, "owner", owner...), turn))
	case len(route) > 0 && len(owner) == 0:
		return carry(comms.AnsweringIn(comms.AnsweringFor(ctx, "route", route...), turn))
	}
	return ctx, func() {} // both in one turn: lanes keep jobs apart, so this is not seen
}
