package runtime

import "context"

// What TestStopsChild calls that differs between releases.

func setStopHook(f func(string)) { stepHook.Store(&f) }

func stopAnswer(rt *KarmaxRuntime, ctx context.Context, kind string, payload map[string]any) {
	rt.resolveWaiters(ctx, "", kind, payload)
}
