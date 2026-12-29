package views

import "context"

type callerKey struct{}

// WithCaller marks a call with what the daemon knows of who makes it. Only the
// daemon calls it: nothing a caller sends ends up here.
func WithCaller(ctx context.Context, who string) context.Context {
	return context.WithValue(ctx, callerKey{}, who)
}

type onlyOwnKey struct{}

// OnlyOwn marks a call that may make views, up to a small share of the places,
// and change those last saved under its own name, and no other.
func OnlyOwn(ctx context.Context) context.Context {
	return context.WithValue(ctx, onlyOwnKey{}, true)
}

// IsOnlyOwn reports whether OnlyOwn marked the call.
func IsOnlyOwn(ctx context.Context) bool {
	only, _ := ctx.Value(onlyOwnKey{}).(bool)
	return only
}

// CallerFrom is who a call is from: KARMAX itself when nobody else was marked,
// for a tool it calls in its own turn goes through no door that could mark it.
func CallerFrom(ctx context.Context) string {
	if who, _ := ctx.Value(callerKey{}).(string); who != "" {
		return who
	}
	return "KARMAX"
}
