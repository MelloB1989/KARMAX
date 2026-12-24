package agent

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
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
		if a.InOperatorChat(e) || a.FromOperator(e) {
			return ctx, func() {}
		}
		if !a.circleOf(e).Own() {
			return ctx, func() {}
		}
		got := f(ctx, e)
		if got == "" || item != "" && got != item {
			return ctx, func() {}
		}
		item = got
	}
	asks := false
	for _, e := range events {
		asks = asks || a.asksSomebody(e)
	}
	q := a.matterQueue(item)
	limit := time.Duration(0)
	if asks {
		limit = MatterQuestionWait
	}
	if !q.enter(asks, limit) {
		// A question waited its limit behind a slow turn: it goes ahead in a
		// session of its own, with the matter's record only.
		return WithMatter(WithMatterOnce(ctx), item), func() { a.leaveQueue(item, q, false) }
	}
	return WithMatter(ctx, item), func() { a.leaveQueue(item, q, true) }
}

// MatterQuestionWait is how long a person's question waits behind a turn of
// its matter before it goes ahead in a one-off session.
var MatterQuestionWait = 2 * time.Minute

type matterOnceKey struct{}

// WithMatterOnce marks a matter's turn that runs beside the matter's own
// session, in one of its own that is closed after it.
func WithMatterOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, matterOnceKey{}, true)
}

// MatterOnce reports WithMatterOnce.
func MatterOnce(ctx context.Context) bool { v, _ := ctx.Value(matterOnceKey{}).(bool); return v }

// asksSomebody: a person's message, which goes before news in a matter.
func (a *Agent) asksSomebody(e bus.Event) bool {
	if e.Kind != bus.EventCommsMessage {
		return false
	}
	_, owner := e.Payload[WorkAnswersKey]
	return !owner
}

// matterQ is one matter's turns: one at a time, questions first.
type matterQ struct {
	mu      sync.Mutex
	busy    bool
	users   int // waiting or in, so an idle queue is dropped
	waiting []*matterWaiter
}

type matterWaiter struct {
	asks bool
	go_  chan struct{}
	gone bool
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

// enter waits for the matter's turn; false when limit passed first (zero:
// no limit).
func (q *matterQ) enter(asks bool, limit time.Duration) bool {
	q.mu.Lock()
	if !q.busy {
		q.busy = true
		q.mu.Unlock()
		return true
	}
	w := &matterWaiter{asks: asks, go_: make(chan struct{})}
	i := len(q.waiting)
	if asks {
		i = 0
		for i < len(q.waiting) && q.waiting[i].asks {
			i++
		}
	}
	q.waiting = append(q.waiting[:i], append([]*matterWaiter{w}, q.waiting[i:]...)...)
	q.mu.Unlock()
	var timeout <-chan time.Time
	if limit > 0 {
		t := time.NewTimer(limit)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case <-w.go_:
		return true
	case <-timeout:
		q.mu.Lock()
		defer q.mu.Unlock()
		select {
		case <-w.go_:
			return true // given the turn as the limit passed
		default:
		}
		w.gone = true
		return false
	}
}

// leaveQueue ends a turn (or a one-off beside it) and drops an idle queue.
func (a *Agent) leaveQueue(item string, q *matterQ, held bool) {
	q.mu.Lock()
	if held {
		q.busy = false
		for len(q.waiting) > 0 {
			w := q.waiting[0]
			q.waiting = q.waiting[1:]
			if !w.gone {
				q.busy = true
				close(w.go_)
				break
			}
		}
	}
	q.users--
	idle := q.users == 0 && !q.busy
	q.mu.Unlock()
	if idle {
		key := a.Def().ID + "\x00" + item
		matterQueues.Lock()
		if cur := matterQueues.m[key]; cur == q {
			q.mu.Lock()
			if q.users == 0 && !q.busy {
				delete(matterQueues.m, key)
			}
			q.mu.Unlock()
		}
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
