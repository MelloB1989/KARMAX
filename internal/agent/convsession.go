package agent

import (
	"context"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
)

// One session per conversation.
//
// An agent's turns used to share one harness session, whoever they were
// for: two people's chats mixed in one context, each waited behind the
// other, and the agent greeted someone it had been talking to minutes
// before because the shared session had moved on. Now a turn for an event
// that belongs to a conversation (bus.ConversationOf) runs in that
// conversation's own session, keyed "<agent session>:conv:<channel>:<id>";
// an event that belongs to none (a scheduled job, a loop's ask, an alarm)
// keeps the agent's own session. See docs/CONVERSATIONS.md.

type conversationKeyCtx struct{}

// WithConversationKey carries the conversation a turn is for (a
// bus.Conversation key, "conv:…") with the call, as WithTurnContext carries
// its context: the brain is shared, the conversation is the call's.
func WithConversationKey(ctx context.Context, key string) context.Context {
	if strings.TrimSpace(key) == "" {
		return ctx
	}
	return context.WithValue(ctx, conversationKeyCtx{}, key)
}

// ConversationKeyFrom is the conversation a call is for, "" for none.
func ConversationKeyFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	k, _ := ctx.Value(conversationKeyCtx{}).(string)
	return k
}

// ConversationMarker separates an agent's session key from the conversation
// a session of it is for.
const ConversationMarker = ":conv:"

// ConversationSessionKey is the session an agent whose own session is base
// runs a turn for conversation conv in: base itself when conv is "".
func ConversationSessionKey(base, conv string) string {
	conv = strings.TrimSpace(conv)
	if conv == "" {
		return base
	}
	return base + ":" + conv
}

// SplitConversationSessionKey undoes ConversationSessionKey: the agent's own
// session key, and the conversation ("conv:…", "" when the key is not a
// conversation's).
func SplitConversationSessionKey(key string) (base, conv string) {
	i := strings.Index(key, ConversationMarker)
	if i < 0 {
		return key, ""
	}
	return key[:i], key[i+1:]
}

// ConversationKeyOf is the conversation evt belongs to, "" for none: the one
// its emitter declared, or, for a background delegation's result, the
// conversation of the session that started it, so the result is told where
// the work was asked for.
func ConversationKeyOf(evt bus.Event) string {
	if c, ok := bus.ConversationOf(evt); ok {
		return c.Key()
	}
	if evt.Kind == bus.EventDelegationDone {
		if s, _ := evt.Payload["origin_session"].(string); s != "" {
			_, conv := SplitConversationSessionKey(s)
			return conv
		}
	}
	return ""
}

// HarnessUserMessage is the message a harness turn's call answers, as the
// agent wrote it before the per-turn context was put in front of it: what a
// conversation's recap remembers of the turn. "" when the call did not
// carry one.
func HarnessUserMessage(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	m, _ := ctx.Value(harnessUserMessageCtx{}).(string)
	return m
}

type harnessUserMessageCtx struct{}
