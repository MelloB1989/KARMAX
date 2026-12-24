package agent

import (
	"context"
	"strings"
	"sync"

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
	mu := a.matterLock(item)
	mu.Lock()
	return WithMatter(ctx, item), mu.Unlock
}

var matterLocks sync.Map // agent id + item -> *sync.Mutex

func (a *Agent) matterLock(item string) *sync.Mutex {
	mu, _ := matterLocks.LoadOrStore(a.Def().ID+"\x00"+item, &sync.Mutex{})
	return mu.(*sync.Mutex)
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

func (a *Agent) answeringContext(ctx context.Context, events []bus.Event) context.Context {
	a.mu.RLock()
	on := a.answering
	a.mu.RUnlock()
	if !on || len(events) == 0 {
		return ctx
	}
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
	switch {
	case len(owner) > 0 && len(route) == 0:
		return comms.AnsweringFor(ctx, "owner", owner...)
	case len(route) > 0 && len(owner) == 0:
		return comms.AnsweringFor(ctx, "route", route...)
	}
	return ctx // both in one turn: lanes keep jobs apart, so this is not seen
}
