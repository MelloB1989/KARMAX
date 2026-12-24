package comms

import (
	"context"
	"testing"
)

func TestWToolTwice(t *testing.T) {
	for _, on := range []string{"", "1"} {
		a, _, _ := twoRuns(t)
		t.Setenv("KARMAX_COMMS_SEND_ONCE", on)
		defaultManager.Store(a)
		n := 0
		o := Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Text: "Lunch at one?"}
		send := func() error { n++; return nil }
		_ = Guarded(context.Background(), o, send)
		err := Guarded(context.Background(), o, send)
		t.Logf("once=%q tool path: out=%d second=%v", on, n, err)
		n = 0
		_ = Guarded(WithSendKey(context.Background(), "a"), o, send)
		_ = Guarded(WithSendKey(context.Background(), "b"), o, send)
		t.Logf("once=%q with own keys: out=%d", on, n)
	}
}
