package runtime

import (
	"context"
	"testing"
)

// A turn of another circle that a stop cuts off is not answered with the fixed
// words, which would close it, and the operator is not told a session is down.
func TestACutCircleTurnIsNotAnswered(t *testing.T) {
	for _, api := range []bool{false, true} {
		r := newCircleRig(t, fakeLogin, api)
		ctx, cut := context.WithCancel(turnOf(colleague, "dm", false))
		cut()
		turn, err := r.sender.Send(ctx, "agent:a", "agent", "hello")
		if err == nil || turn.Available || turn.Text != "" {
			t.Errorf("api %v: turn %+v, err %v", api, turn, err)
		}
		r.mu.Lock()
		if len(r.told) != 0 {
			t.Errorf("api %v: told %q", api, r.told)
		}
		r.mu.Unlock()
	}
}
