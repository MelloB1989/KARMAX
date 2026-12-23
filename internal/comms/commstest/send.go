package commstest

import (
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

// SendResult is how the fake provider answers a send.
type SendResult int

const (
	SendOK          SendResult = iota // posted
	SendRateLimited                   // too many requests, retry later
	SendRejected                      // refused for good
	SendTimeout                       // no answer: it may or may not have posted
)

// SendProbe is a harness whose fake provider answers a send as told.
type SendProbe interface {
	Send(t *testing.T, result SendResult) error
}

// A send succeeds, or fails with an error that says what to do next: wait,
// give up, or never repeat it blindly.
func checkTypedSend(t *testing.T, h Harness) {
	p, ok := h.(SendProbe)
	if !ok {
		t.Fatal("declared supported, but the harness cannot script a send (SendProbe)")
	}
	if err := p.Send(t, SendOK); err != nil {
		t.Errorf("a send the provider accepted failed: %v", err)
	}
	var limited comms.ErrRateLimited
	if err := p.Send(t, SendRateLimited); !errors.As(err, &limited) || limited.After <= 0 {
		t.Errorf("rate limited: %v, want ErrRateLimited with a wait", err)
	}
	if err := p.Send(t, SendRejected); !errors.Is(err, comms.ErrRejected) {
		t.Errorf("rejected: %v, want ErrRejected", err)
	}
	if err := p.Send(t, SendTimeout); !errors.Is(err, comms.ErrUnknownOutcome) {
		t.Errorf("timed out: %v, want ErrUnknownOutcome", err)
	}
}
