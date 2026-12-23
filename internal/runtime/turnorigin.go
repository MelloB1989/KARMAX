package runtime

import (
	"context"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Whose turn it is.
//
// A turn that runs in a harness session calls tools over HTTP, and the call
// does not say which turn made it. So besides marking the context, which
// reaches tools called in-process, the runtime counts the running turns that
// someone other than the operator started: while there is one, a call that
// cannot be placed may be theirs.

type outsiderKey struct{}

// outsiderGrace is how long a turn that ended in an error still counts: one
// that was given up on may still be running in its session.
const outsiderGrace = 10 * time.Minute

// beginTurn marks ctx with whether an outsider started the turn, and counts it
// until the returned func is called with how the turn ended.
func (rt *KarmaxRuntime) beginTurn(ctx context.Context, outsider bool) (context.Context, func(error)) {
	ctx = context.WithValue(ctx, outsiderKey{}, outsider)
	if !outsider {
		return ctx, func(error) {}
	}
	rt.outsiders.Add(1)
	var once sync.Once
	return ctx, func(err error) {
		once.Do(func() {
			if err != nil {
				time.AfterFunc(outsiderGrace, func() { rt.outsiders.Add(-1) })
				return
			}
			rt.outsiders.Add(-1)
		})
	}
}

// beginEventTurn is beginTurn for the turn an agent gives one event.
func (rt *KarmaxRuntime) beginEventTurn(ctx context.Context, evt bus.Event) (context.Context, func(error)) {
	return rt.beginTurn(ctx, startedByOutsider(evt, rt.knownOperatorChat))
}

// outsiderAsking reports whether a tool call may be for someone who is not the
// operator.
func (rt *KarmaxRuntime) outsiderAsking(ctx context.Context) bool {
	if outsider, marked := ctx.Value(outsiderKey{}).(bool); marked {
		return outsider
	}
	return rt.outsiders.Load() > 0
}

// startedByOutsider reports whether a person who is not known to be the
// operator started evt's turn. A message nobody can be named for counts. Mail
// and chats read through a source always do: a sender's address there is not
// proof of who wrote it.
func startedByOutsider(evt bus.Event, isOperatorChat func(agentID, chatID string) bool) bool {
	if evt.Kind == bus.EventCommsMessage {
		if fromOperator, _ := evt.Payload["sender_is_operator"].(bool); fromOperator {
			return false
		}
		// In a group, the chat being the operator's says nothing of the sender.
		group, _ := evt.Payload["is_group"].(bool)
		return group || !isOperatorTurn(evt, isOperatorChat)
	}
	_, inConversation := bus.ConversationOf(evt)
	return inConversation
}

// loopForOutsider reports whether a loop's run was triggered by an outsider's
// message. A schedule, a timer or a person's "run it now" is not one.
func (rt *KarmaxRuntime) loopForOutsider(t loopkit.Trigger) bool {
	if t.Kind != loopkit.TriggerEvent && t.Kind != loopkit.TriggerWebhook {
		return false
	}
	kind, _ := t.Payload["event_kind"].(string)
	evt := bus.Event{Kind: bus.EventKind(kind), AgentID: rt.loopDefaultAgent, Payload: t.Payload}
	return startedByOutsider(evt, rt.knownOperatorChat)
}

// knownOperatorChat is isOperatorChat, except that an agent that cannot be
// found makes the chat unknown rather than the operator's.
func (rt *KarmaxRuntime) knownOperatorChat(agentID, chatID string) bool {
	if rt.agents == nil {
		return false
	}
	a, ok := rt.agents.Get(agentID)
	return ok && a != nil && a.IsOperatorChat(chatID)
}
