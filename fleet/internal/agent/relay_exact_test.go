package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// relays is how often the runner started a relay's claude: a model call each.
func (f *fakeRunner) relays() (n int) {
	for _, c := range f.calls {
		if slices.Contains(c, "-p") {
			n++
		}
	}
	return n
}

// A session of a similar name is not the receiver: asked for a name nobody
// has, the relay's model once picked it, message after message.
func TestARelayToANameNobodyHasIsNotSentToASimilarOne(t *testing.T) {
	t.Parallel()
	for _, names := range [][]string{{"agent-03 work continuation"}, {"Agent-03"}, {"agent-03:2", "agent-0"}, {}} {
		r := &fakeRunner{names: names, answer: func([]string) (string, error) {
			return relayStream("agent-03 work continuation", true, "sent"), nil
		}}
		err := newAgent(r).Relay(context.Background(), "agent-03", "operator", "go")
		if err == nil || !strings.Contains(err.Error(), "no session has this name") {
			t.Errorf("sessions %q: err = %v", names, err)
		}
		if n := r.relays(); n != 0 {
			t.Errorf("sessions %q: %d relays started", names, n)
		}
	}
}

// SendMessage refuses a name two sessions share, so a relay to it is a model
// call for nothing.
func TestARelayToANameTwoSessionsShareIsNotStarted(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{names: []string{"agent-03", "agent-03"}, answer: func([]string) (string, error) {
		return relayStream("agent-03", false, "2 agents are named 'agent-03'."), nil
	}}
	err := newAgent(r).Relay(context.Background(), "agent-03", "operator", "go")
	if err == nil || !strings.Contains(err.Error(), "more than one session has this name") || r.relays() != 0 {
		t.Fatalf("err = %v after %d relays", err, r.relays())
	}
}

// A session list that cannot be read says nothing about who is there.
func TestARelayWithoutASessionListIsNotStarted(t *testing.T) {
	t.Parallel()
	for name, r := range map[string]*fakeRunner{
		"the exec fails":   {listErr: errors.New("connection refused")},
		"claude fails":     {list: "!!FAILED\n"},
		"it is not a list": {list: "oops"},
	} {
		err := newAgent(r).Relay(context.Background(), "agent-03", "operator", "go")
		if err == nil || strings.Contains(err.Error(), "no session has this name") || r.relays() != 0 {
			t.Errorf("%s: err = %v after %d relays", name, err, r.relays())
		}
	}
}
