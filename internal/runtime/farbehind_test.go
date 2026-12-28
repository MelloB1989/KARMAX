package runtime

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
)

// perChatSender holds the turns of the kill chat, and answers any other's.
type perChatSender struct{ hold chan struct{} }

func (p perChatSender) Send(ctx context.Context, sys, user, text string) (agent.HarnessTurn, error) {
	if strings.Contains(text, "from elsewhere") {
		return agent.HarnessTurn{Available: true, Text: "about elsewhere"}, nil
	}
	return heldSender{p.hold}.Send(ctx, sys, user, text)
}

// Sixty messages of one chat at once while its first turn takes long: each is
// journalled at once, none is given up, they are answered in order, and another
// chat's message is not held up behind them.
func TestAChatFarBehindLosesNothingAndHoldsUpNobody(t *testing.T) {
	words := killWordsN(60)
	withKillWords(t, words)
	rt, a, sent := mailboxRuntime(t)
	rt.routedKinds = []bus.EventKind{bus.EventCommsMessage}
	hold := make(chan struct{})
	a.SetHarnessBrain(agent.NewHarnessBrain(perChatSender{hold}, "agent:a", "agent", nil))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	rt.startAgentRouter(ctx)
	for _, e := range killMessages(words, time.Now()) {
		if err := rt.bus.Publish(e); err != nil {
			t.Fatal(err)
		}
	}
	other := killMessages([]string{"from elsewhere"}, time.Now())[0]
	other.ID = "elsewhere"
	other.Payload["channel_id"], other.Payload["sender_id"] = "elsewhere", "elsewhere"
	if err := rt.bus.Publish(other); err != nil {
		t.Fatal(err)
	}

	// Each message has its row before the first is answered: that is what a
	// restart takes up (TestAProcessKilledTwiceAtRandomMomentsLosesNothing).
	var rows int
	for end := time.Now().Add(4 * time.Second); rows < len(words)+1 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if err := rt.store.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status IN ('running', 'ok')`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
	}
	if rows != len(words)+1 {
		t.Errorf("%d of %d messages have an open turn while the first is at work", rows, len(words)+1)
	}
	var state string
	for end := time.Now().Add(4 * time.Second); state != "ok" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		_ = rt.store.DB().QueryRow(`SELECT status FROM agent_turns WHERE event_id = 'elsewhere'`).Scan(&state)
	}
	if state != "ok" {
		t.Errorf("the other chat's message is %q while the first chat is at work", state)
	}
	close(hold)
	var got []string
	for end := time.Now().Add(30 * time.Second); len(got) < len(words) && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		got = got[:0]
		for _, s := range sent() {
			if s != "about elsewhere" {
				got = append(got, s)
			}
		}
	}
	for i, w := range words {
		if i >= len(got) || got[i] != "about "+w {
			t.Fatalf("answered %d of %d, or out of order at %s: %q", len(got), len(words), w, got)
		}
	}
	if dead, err := rt.store.DeadLetters(10); err != nil || len(dead) != 0 {
		t.Errorf("given up: %v (%v)", fmt.Sprint(dead), err)
	}
}
