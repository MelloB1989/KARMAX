// Package circle says whose session a turn goes to. With KARMAX_PEOPLE=on a
// Claude Code session answers one circle of readers for its whole life: the
// operator alone, one other person, or one group. What a session read for one
// circle stays in its context, and what it started outlives the turn, so a
// turn of another circle never goes to it.
package circle

import (
	"context"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
)

// Kind is who reads what a session says.
type Kind string

const (
	// Operator: their direct chats, the app, their own work, loops and sweeps.
	Operator Kind = "operator"
	// Person: one other person, in a direct chat.
	Person Kind = "person"
	// Group: one group, whoever in it speaks, the operator too.
	Group Kind = "group"
)

// Circle is the readers of one session.
type Circle struct {
	Kind Kind
	// Conversation is the chat's key; empty for the operator's circle.
	Conversation string
	// Source is the chat, as a token binds a session to it: never the
	// operator's, whoever speaks.
	Source memory.Source
	// ByOperator: the operator speaks in this turn, so what is decided in it is
	// theirs to decide. The readers stay the circle's.
	ByOperator bool
	// Event is the bus event of the turn, for the work item it is filed under.
	Event string
}

// TheOperator is the operator's circle.
var TheOperator = Circle{Kind: Operator}

// ownInbox are channels where the operator's own account received something and
// nobody spoke to KARMAX: the work is the operator's (toolscope's ownInbox).
var ownInbox = []string{"gmail", "github", "gcal"}

// Of is the circle of a turn from src. audience is the chat's, as comms says
// it ("dm", "group", "public", or unknown); fromOperator is whether the
// operator wrote it. A turn that is nobody's chat is the operator's.
func Of(src memory.Source, audience string, fromOperator bool) Circle {
	if src.Operator || src.Conversation == "" || slices.Contains(ownInbox, strings.ToLower(src.Channel)) {
		return TheOperator
	}
	c := Circle{Kind: Person, Conversation: src.Conversation, ByOperator: fromOperator,
		Source: memory.Source{Channel: src.Channel, Account: src.Account, Chat: src.Chat,
			Conversation: src.Conversation, Boundary: src.Boundary}}
	switch strings.ToLower(strings.TrimSpace(audience)) {
	case "group", "public":
		c.Kind = Group
	}
	return c
}

// Own reports the operator's circle.
func (c Circle) Own() bool { return c.Kind == Operator || c.Kind == "" }

// Key names the circle's session among an agent's: "" for the operator's,
// whose sessions keep the keys they had.
func (c Circle) Key() string {
	if c.Own() {
		return ""
	}
	return string(c.Kind) + ":" + c.Conversation
}

// Same reports two turns that may share a session.
func (c Circle) Same(o Circle) bool { return c.Key() == o.Key() }

type ctxKey struct{}

// With carries the turn's circle.
func With(ctx context.Context, c Circle) context.Context { return context.WithValue(ctx, ctxKey{}, c) }

// From is the turn's circle, and whether one was set. A turn that set none is
// routed by its memory source (FromSource).
func From(ctx context.Context) (Circle, bool) {
	c, ok := ctx.Value(ctxKey{}).(Circle)
	return c, ok
}

// FromSource is the circle of a turn that only says its memory source: a
// loop's run. Without the chat's audience it is a person's circle, by chat.
func FromSource(ctx context.Context) Circle {
	if c, ok := From(ctx); ok {
		return c
	}
	return Of(memory.SourceFrom(ctx), "", false)
}
