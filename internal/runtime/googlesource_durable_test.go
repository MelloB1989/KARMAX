package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A signed-out alert whose publish fails is not marked told, so the next tick
// tells it, once, under an id that a republish would share.
func TestASignedOutAlertWhosePublishFailsIsToldNextTick(t *testing.T) {
	r := newGoogleRig(t, noEnv)
	r.failAuth = true
	inner := r.g.publish
	fail := 1
	tries := 0
	r.g.publish = func(e bus.Event) error {
		if e.Payload["type"] == "account.signed_out" {
			tries++
			if fail > 0 {
				fail--
				return errors.New("bus down")
			}
		}
		return inner(e)
	}
	for i := 0; i < 3; i++ {
		if err := r.g.tick(context.Background(), "gcal"); err != nil {
			t.Fatalf("tick: %v", err)
		}
	}
	if n, _ := signOuts(r); n != 1 || tries != 2 {
		t.Fatalf("told %d times in %d tries, want once after one retry", n, tries)
	}
	for _, e := range r.published {
		if e.Payload["type"] != "account.signed_out" {
			continue
		}
		key, _ := e.Payload["key"].(string)
		if want := bus.StableID("gcal", "priya@example.com", key); e.ID != want {
			t.Errorf("the alert's id %q is not derived from its key (%q)", e.ID, want)
		}
	}
}
