package runtime

import "context"

// sessionFor is the session under key that the turn of ctx goes to.
func (rt *KarmaxRuntime) sessionFor(ctx context.Context, key string) string { return key }

// pastFor is what a session that has had no turn yet is told of its chat.
func (rt *KarmaxRuntime) pastFor(ctx context.Context, key, kind, text string) string { return "" }
