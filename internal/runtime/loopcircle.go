package runtime

import (
	"context"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Whose a loop's run is, with KARMAX_PEOPLE=on.

// circle is whom this run is for: the operator, when nothing outside started
// it, else whoever the event that did is of.
func (k *loopKit) circle() circle.Circle {
	switch k.trigger.Kind {
	case loopkit.TriggerSchedule, loopkit.TriggerManual, "":
		return circle.TheOperator
	case "retry":
		if len(k.trigger.Payload) == 0 {
			return circle.TheOperator // a bare retry: it is about nobody's message
		}
	}
	evt := bus.Event{Kind: k.triggerKind(), Payload: k.trigger.Payload}
	str := func(key string) string { v, _ := evt.Payload[key].(string); return v }
	return circle.OfEvent(evt, circle.Heard{Source: k.source(),
		FromOperator: evt.Kind == bus.EventCommsMessage && k.triggerFromOperator(),
		Direct:       str("audience") == "dm" || comms.PrivateChat(str("channel_type"), str("channel_id"))})
}

// whose is ctx with where the run came from and whom it is for.
func (k *loopKit) whose(ctx context.Context) context.Context {
	ctx = memory.WithSource(ctx, k.source())
	if !circle.Gated() && (k.rt == nil || k.rt.circles == nil) {
		return ctx
	}
	if c := k.circle(); !c.Own() {
		return circle.With(ctx, c)
	}
	return circle.Own(ctx, circle.ByLoop)
}

// warm answers a loop's classification or summary from a warm session. What it
// reads may be any chat's, so with KARMAX_PEOPLE on it is a session without a
// tool, and one for each circle: a run about a chat uses that chat's, and a run
// about nobody's message the loop's own, whose result is the operator's.
func (k *loopKit) warm(ctx context.Context, key, kind, prompt string) (string, error) {
	ctx = k.whose(ctx)
	if k.rt.circles != nil {
		turn, err := k.rt.circles.cut(ctx, key, kind, prompt)
		return turn.Text, err
	}
	turn, err := k.rt.harness.Send(ctx, key, kind, prompt)
	return turn.Text, err
}

// sessionCircle is whom one run of a session answers now. Between turns an
// unconfined session is still the operator's: the gate lets nobody else open one.
func (rt *KarmaxRuntime) sessionCircle(run string) (circle.Circle, bool) {
	if rt.harness == nil {
		return circle.Circle{}, false
	}
	key, _, ok := rt.harness.Run(run)
	if !ok {
		return circle.Circle{}, false
	}
	if ctx := rt.harness.TurnContext(run); ctx != nil {
		if c, ok := circle.From(ctx); ok {
			return c, true
		}
	}
	return circle.TheOperator, !harness.IsConfinedKey(key)
}

// taskCircle puts whom a task is for in the context of its rounds. A task's
// session has a shell, so one that the operator's own work did not make is not
// run: ok is false.
func (rt *KarmaxRuntime) taskCircle(ctx context.Context, t store.Task) (context.Context, bool) {
	if !circle.Gated() {
		return ctx, true
	}
	if c, ok := circle.Decode(t.Circle); !ok || !c.Own() {
		return ctx, false
	}
	return circle.Own(ctx, circle.ByTask), true
}

// sharedOperatorChats are the entries of the operator's chats known to be shared.
func sharedOperatorChats(on []operatorChannel) (out []string) {
	for _, ch := range on {
		for _, c := range ch.chats {
			if !comms.PrivateChat(ch.kind, c) {
				out = append(out, c)
			}
		}
	}
	return out
}
