package runtime

import "context"

// What TestStopsChild calls that differs between releases. This one has no
// named steps of its own.

func setStopHook(func(string)) {}

func stopAnswer(rt *KarmaxRuntime, ctx context.Context, kind string, payload map[string]any) {
	rt.resolveWaiters(ctx, kind, payload)
}
