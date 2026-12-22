package agent

import (
	"context"
	"strings"
	"testing"
)

func TestARelayKeepsNoTranscript(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func([]string) (string, error) { return relayStream("agent-03", true, "sent"), nil }}
	if err := newAgent(r).Relay(context.Background(), "agent-03", "agent-05", "hi"); err != nil {
		t.Fatal(err)
	}
	if rest := strings.Join(r.calls[0], " "); !strings.Contains(rest, "claude -p --no-session-persistence") {
		t.Fatalf("a relay persists its session: %s", rest)
	}
}
