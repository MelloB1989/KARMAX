package tools

import (
	"context"
	"strings"
)

// CallerSessionHeader carries, on a tool call made from a harness session's
// shell (karmax tool call …), the supervisor key of the session that made
// it. The CLI sets it from the session's environment; the API puts it in the
// call's context. It lets work the call starts and finishes later — a
// background delegation — return to the conversation that started it.
const CallerSessionHeader = "X-Karmax-Harness-Session"

type callerSessionKey struct{}

// WithCallerSession marks ctx as a tool call made from session key.
func WithCallerSession(ctx context.Context, key string) context.Context {
	key = strings.TrimSpace(key)
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, callerSessionKey{}, key)
}

// CallerSession is the harness session a tool call came from, "" when it
// did not come from one (or did not say).
func CallerSession(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	k, _ := ctx.Value(callerSessionKey{}).(string)
	return k
}
