package voice

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// chanLine is a Line that is not a websocket: an integration with a transport
// of its own, as a telephony provider's adapter would be.
type chanLine struct {
	in     chan Message
	bad    chan struct{}
	out    chan Message
	closed chan struct{}
}

func newChanLine() *chanLine {
	return &chanLine{in: make(chan Message, 8), bad: make(chan struct{}, 2), out: make(chan Message, 32), closed: make(chan struct{})}
}

func (l *chanLine) Read(ctx context.Context) (Message, error) {
	select {
	case m, ok := <-l.in:
		if !ok {
			return Message{}, io.EOF
		}
		return m, nil
	case <-l.bad:
		return Message{}, ErrMalformed
	case <-ctx.Done():
		return Message{}, ctx.Err()
	}
}

func (l *chanLine) Write(_ context.Context, m Message) error {
	l.out <- m
	return nil
}

func (l *chanLine) Close() { close(l.closed) }

func (l *chanLine) next(t *testing.T, kind string) Message {
	t.Helper()
	for {
		select {
		case m := <-l.out:
			if m.Type == kind {
				return m
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %q from the brain", kind)
		}
	}
}

// A conversation runs over any Line: the loop that holds a call knows nothing
// of how the messages travel, which is what lets an integration that is not
// wacli hold one. The integration says who it is and whether it can vouch for
// the caller, and the brain is told.
func TestAConversationRunsOverAnyLine(t *testing.T) {
	line := newChanLine()
	var got Call
	brain := &testBrain{notices: make(chan Reply), ended: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Serve(context.Background(), line, func(c Call) Brain { got = c; return brain }, zap.NewNop())
	}()

	line.bad <- struct{}{} // a frame the adapter could not read comes before the start
	line.in <- Message{Type: "start", CallID: "c1", Peer: "+15550100123", Provider: "telephone", Unverified: true}
	if g := line.next(t, "say"); strings.TrimSpace(g.Text) == "" {
		t.Fatal("no greeting over the line")
	}
	if got.Provider != "telephone" || !got.Unverified || got.Peer != "+15550100123" {
		t.Fatalf("the brain was not told who the line is: %+v", got)
	}

	line.bad <- struct{}{} // and one mid-call does not end it
	line.in <- Message{Type: "utterance", ID: 1, Text: "what time is it"}
	if r := line.next(t, "say"); r.For != 1 || !strings.Contains(r.Text, "what time is it") {
		t.Fatalf("reply = %+v", r)
	}

	close(line.in) // the integration hangs up
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the conversation did not end with its line")
	}
	select {
	case <-line.closed:
	default:
		t.Fatal("Serve did not close the line")
	}
	select {
	case <-brain.ended:
	default:
		t.Fatal("the brain was not told the call ended")
	}
}

type stubProvider struct{ name string }

func (s stubProvider) Name() string                                     { return s.name }
func (s stubProvider) Place(context.Context, string, CallOptions) error { return errors.New("stub") }
func (s stubProvider) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{"events": func(http.ResponseWriter, *http.Request) {}}
}

// An integration is made from its kind and the instance's name for it; a kind
// this build does not have says which it does.
func TestAnIntegrationIsBuiltFromItsKind(t *testing.T) {
	RegisterKind("Stub-Kind", func(s Setup) (Provider, error) {
		if s.Settings["account_env"] != "STUB_ACCOUNT" || s.BrainURL != "ws://brain" || s.Log == nil {
			t.Errorf("setup = %+v", s)
		}
		return stubProvider{s.Name}, nil
	})
	p, err := Build("stub-kind", Setup{Name: "phone", BrainURL: "ws://brain", Settings: map[string]string{"account_env": "STUB_ACCOUNT"}})
	if err != nil || p.Name() != "phone" {
		t.Fatalf("%v %v", p, err)
	}
	if _, ok := p.(Mounter); !ok {
		t.Fatal("an integration with endpoints of its own is a Mounter")
	}
	if _, err := Build("no-such", Setup{Name: "x"}); err == nil || !strings.Contains(err.Error(), "stub-kind") {
		t.Fatalf("an unknown kind must list the known: %v", err)
	}
	if _, err := Build("stub-kind", Setup{}); err == nil {
		t.Fatal("an integration with no name was built")
	}
}
