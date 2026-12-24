package commstest

import (
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// SendResult is how the fake provider answers a send.
type SendResult int

const (
	SendOK          SendResult = iota // posted
	SendRateLimited                   // too many requests, retry later
	SendRejected                      // refused for good
	SendTimeout                       // no answer: it may or may not have posted
	SendServerError                   // the provider failed: it may or may not have posted
)

// ProviderWait is the wait a fake provider asks for when it limits a send.
const ProviderWait = 7 * time.Second

// NoProviderWait is a harness whose provider names no wait when it limits a
// send; the adapter's own wait is checked only to be positive.
type NoProviderWait interface {
	NoProviderWait() string
}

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
	err := p.Send(t, SendRateLimited)
	switch _, own := h.(NoProviderWait); {
	case !errors.As(err, &limited) || limited.After <= 0:
		t.Errorf("rate limited: %v, want ErrRateLimited with a wait", err)
	case !own && limited.After != ProviderWait:
		t.Errorf("rate limited: waits %s, but the provider asked for %s", limited.After, ProviderWait)
	}
	if err := p.Send(t, SendRejected); !errors.Is(err, comms.ErrRejected) {
		t.Errorf("rejected: %v, want ErrRejected", err)
	}
	if err := p.Send(t, SendTimeout); !errors.Is(err, comms.ErrUnknownOutcome) {
		t.Errorf("timed out: %v, want ErrUnknownOutcome", err)
	}
	if _, none := h.(NoServerError); !none {
		if err := p.Send(t, SendServerError); !errors.Is(err, comms.ErrUnknownOutcome) || errors.Is(err, comms.ErrRejected) {
			t.Errorf("server error: %v, want ErrUnknownOutcome, never ErrRejected", err)
		}
	}
}

// NoServerError is a harness whose provider has no server error apart from
// a failure it already scripts.
type NoServerError interface {
	NoServerError() string
}
