package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Whose a loop's run is, with KARMAX_PEOPLE=on.

// circle is whom this run is for: the operator, when nothing outside started
// it, else whoever the event that did is of.
func (k *loopKit) circle() circle.Circle {
	if r, ok := k.waited(); ok {
		if c, ok := circle.Decode(r.Circle); ok {
			return c
		}
		return circle.Circle{Kind: circle.Unknown}
	}
	switch k.trigger.Kind {
	case loopkit.TriggerSchedule, loopkit.TriggerManual, "":
		return circle.TheOperator
	case "retry":
		if len(k.trigger.Payload) == 0 {
			return circle.TheOperator // a bare retry: it is about nobody's message
		}
	}
	evt := k.triggerEvent()
	str := func(key string) string { v, _ := evt.Payload[key].(string); return v }
	return circle.OfEvent(evt, circle.Heard{Source: k.source(),
		FromOperator: evt.Kind == bus.EventCommsMessage && k.triggerFromOperator(),
		Direct:       str("audience") == "dm" || comms.PrivateChat(str("channel_type"), str("channel_id"))})
}

// whose is ctx with where the run came from and whom it is for.
func (k *loopKit) whose(ctx context.Context) context.Context {
	if !circle.Gated() && (k.rt == nil || k.rt.circles == nil) {
		return ctx // a caller that named the source before still does
	}
	ctx = memory.WithSource(k.ofTurn(ctx), k.source())
	if c := k.circle(); !c.Own() {
		return circle.With(ctx, c)
	}
	return circle.Own(ctx, circle.ByLoop)
}

// ofTurn is ctx for a question a run puts, which notes for the run what it is
// shown: what the run writes down or leaves for later may repeat any of it.
func (k *loopKit) ofTurn(ctx context.Context) context.Context {
	t := memory.TurnFrom(ctx)
	switch {
	case t == nil && k.shown == nil:
		return memory.InTurn(ctx, new(memory.Turn))
	case k.shown == nil:
		return ctx
	}
	return memory.InTurn(ctx, memory.JoinTurns(k.shown, t)) // a turn that is not the run's is told as well
}

type writingKey struct{}

// writingFrom is what to call right before the turn of ctx is written to its
// session, nil when nobody asked.
func writingFrom(ctx context.Context) func() {
	f, _ := ctx.Value(writingKey{}).(func())
	return f
}

// asking is around a question the run puts to a session of another circle,
// which may act in that chat by itself. The trigger counts as acted from right
// before the question is written to the session until it is known to have done
// nothing: a process killed at any moment between does not put it again, and one
// killed while the question still waits for a session does.
func (k *loopKit) asking(ctx context.Context) (context.Context, func(acted bool)) {
	key := triggerKey(k.loopName, k.trigger)
	if key == "" || k.rt.store == nil {
		return ctx, func(bool) {}
	}
	note := func(err error) {
		if err != nil {
			k.rt.log.Warn("could not record that a loop's question may act", zap.String("loop", k.loopName), zap.Error(err))
		}
	}
	var put atomic.Bool
	writing := func() {
		if put.Swap(true) {
			return
		}
		if k.run != nil {
			k.run.mu.Lock()
			defer k.run.mu.Unlock()
			k.run.asking++
		}
		note(k.rt.store.AskForLoopTrigger(key))
	}
	return context.WithValue(agent.CallerTells(ctx), writingKey{}, writing), func(acted bool) {
		last := put.Load()
		if last && k.run != nil {
			k.run.mu.Lock()
			defer k.run.mu.Unlock()
			k.run.asking--
			last = k.run.asking == 0
		}
		switch {
		case acted:
			note(k.rt.store.MarkLoopTriggerActed(key))
			if ctx.Err() != nil {
				k.rt.tellLoopActed(k.loopName, key, conversationOf(k.trigger), false)
			}
		case last:
			note(k.rt.store.AnsweredLoopTrigger(key))
		}
	}
}

// mayHaveActed is agent.MayHaveActed of a turn a loop had of a session itself.
func (rt *KarmaxRuntime) mayHaveActed(k *loopKit, turn harness.Turn, err error) bool {
	if err != nil && turn.Unsure {
		return true
	}
	if len(turn.ToolCalls) == 0 {
		return false
	}
	if k == nil || rt.agents == nil {
		return true
	}
	ag, ok := rt.agents.Get(k.agentID)
	if !ok || ag == nil {
		return true
	}
	calls := make([]karmahelper.ToolCallRecord, len(turn.ToolCalls))
	for i, c := range turn.ToolCalls {
		calls[i].Name = c.Name
	}
	return ag.MayHaveActed(calls, nil)
}

// tellLoopActed tells the operator, once for a trigger, that its run was cut
// off or failed after it acted, or may have, and is not run again.
func (rt *KarmaxRuntime) tellLoopActed(loop, key, conversation string, unsure bool) {
	did := "after it had already acted there"
	if unsure {
		did = "and may already have acted there"
	}
	rt.notifyOnce("loop-acted:"+key, rt.loopDefaultAgent, "abandoned",
		fmt.Sprintf("Loop %q was cut off mid-way", loop),
		fmt.Sprintf("%s stopped while handling a message (%s) %s, so it is not run again. Check that conversation.", loop, conversation, did))
}

// warm answers a loop's classification or summary from a warm session. What it
// reads may be any chat's, so with KARMAX_PEOPLE on it is a session without a
// tool, and one for each circle: a run about a chat uses that chat's, and a run
// about nobody's message the loop's own, whose result is the operator's. With
// KARMAX_MEMORY_SCOPES=on it is one for each of them too (sessionFor).
func (k *loopKit) warm(ctx context.Context, key, kind, prompt string) (string, error) {
	ctx = k.whose(memory.WithSource(k.ofTurn(ctx), k.source()))
	if k.rt.circles != nil {
		turn, err := k.rt.circles.cut(ctx, key, kind, prompt)
		return turn.Text, err
	}
	turn, err := k.rt.harness.Send(ctx, k.rt.sessionFor(ctx, key), kind, prompt)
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

// waitedRun is whose a run is, kept while it waits for an event. What wakes it
// is data in it and never decides that again.
type waitedRun struct {
	Circle string        `json:"circle"`
	Source memory.Source `json:"source"`
}

func (k *loopKit) waited() (r waitedRun, ok bool) {
	if !circle.Gated() {
		return r, false
	}
	raw, ok := k.trigger.Payload[bus.PayloadRun].(string)
	if !ok {
		return r, false
	}
	_ = json.Unmarshal([]byte(raw), &r) // unreadable: it is nobody's
	r.Source = r.Source.Resumed()
	return r, true
}

// whoWaits is what a waiter keeps of this run, "" with KARMAX_PEOPLE off.
func (k *loopKit) whoWaits() string {
	if !circle.Gated() {
		return ""
	}
	ctx := k.whose(context.Background())
	raw, _ := json.Marshal(waitedRun{Circle: circle.Stored(ctx), Source: k.source().AfterTurn(ctx).Recorded()})
	return string(raw)
}

// triggerEvent is the event behind the run, with who caused it.
func (k *loopKit) triggerEvent() bus.Event {
	evt := bus.Event{Kind: k.triggerKind(), Payload: k.trigger.Payload}
	if c, _ := k.trigger.Payload[bus.PayloadCause].(string); c != "" && circle.Gated() {
		evt = evt.By(bus.Cause(c))
	}
	return evt
}

// markTriggerCause writes into a trigger's payload what the event itself says of
// its kind and cause, over anything the payload claims.
func markTriggerCause(evt bus.Event, payload map[string]any) {
	if !circle.Gated() {
		return
	}
	delete(payload, bus.PayloadRun)
	delete(payload, bus.PayloadCause)
	delete(payload, bus.PayloadWrapped)
	if evt.Wrapped() {
		payload[bus.PayloadWrapped] = true
	}
	payload["event_kind"], payload["event_id"] = string(evt.Kind), evt.ID
	if c := circle.CauseOf(evt); c != "" {
		payload[bus.PayloadCause] = string(c)
	}
}
