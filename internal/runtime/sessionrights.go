package runtime

import (
	"context"
	"errors"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
)

// Which session a turn goes to when memory is told by who asks. The memory tools
// refuse a group what it may not be told, but a session's own conversation still
// holds what it was told for the operator. So with KARMAX_MEMORY_SCOPES=on each
// chat goes on in a session of its own (circle.SessionKeyFor).

// sessionFor is the session under key that the turn of ctx goes to.
func (rt *KarmaxRuntime) sessionFor(ctx context.Context, key string) string {
	if rt.scopes() != memory.ScopesOn {
		return key
	}
	return circle.SessionKeyFor(key, memory.AskerFrom(ctx))
}

var errOthersSession = errors.New("this session answers somebody else's chat; name it without what follows its key, or write to the chat itself")

// namedSession is sessionFor for a key that the caller wrote. The operator's
// turn does not go to another chat's session: what it says would stay there.
func (rt *KarmaxRuntime) namedSession(ctx context.Context, key string) (string, error) {
	if _, others := circle.SessionKeyOf(key); others && rt.scopes() == memory.ScopesOn && memory.AskerFrom(ctx).Operator {
		return "", errOthersSession
	}
	return rt.sessionFor(ctx, key), nil
}

// maySeeSession reports whether the turn of ctx may be told of the session of
// key, whose name says which chat it answers: the operator's of all, another
// only of its own.
func (rt *KarmaxRuntime) maySeeSession(ctx context.Context, key string) bool {
	if rt.scopes() != memory.ScopesOn || memory.AskerFrom(ctx).Operator {
		return true
	}
	base, _ := circle.SessionKeyOf(key)
	return rt.sessionFor(ctx, base) == key
}

// answering is ctx with whom it answers as its source too, for a call over the
// API, which names them beside it: a session's turn is judged by its source.
func (rt *KarmaxRuntime) answering(ctx context.Context) context.Context {
	if rt.scopes() != memory.ScopesOn {
		return ctx
	}
	who, is := memory.AskerFrom(ctx), memory.SourceFrom(ctx).Asker()
	if who.Operator == is.Operator && who.Conversation == is.Conversation {
		return ctx
	}
	return memory.WithSource(ctx, who.Source())
}

// closeIfIdle closes the sessions under key, whoever they answer. It reports
// whether none is left.
func (rt *KarmaxRuntime) closeIfIdle(key string) bool {
	closed := rt.harness.CloseIfIdle(key)
	for _, k := range rt.harness.Live() {
		if base, others := circle.SessionKeyOf(k); others && base == key {
			closed = rt.harness.CloseIfIdle(k) && closed
		}
	}
	return closed
}

// pastFor gives what a chat's session is told as it starts without a transcript
// (agent.PastOfChat). Nil where there is no chat of somebody else's.
func (rt *KarmaxRuntime) pastFor(ctx context.Context) func(text string) string {
	if rt.scopes() != memory.ScopesOn {
		return nil
	}
	return agent.PastOfChat(ctx, rt.store, rt.log)
}
