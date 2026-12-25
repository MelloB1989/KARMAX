package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// An answer that may not have gone is no answer: its message is still named.
func TestAnUncertainSendAnswersNothing(t *testing.T) {
	a := replyTestAgent(t)
	e := says("a-client", "is it ready")
	for status, left := range map[string]int{store.SendSent: 0, store.SendUnknown: 1} {
		d := &turnDid{Sent: []store.TurnSend{{Chat: "a-client", Status: status}}}
		if got := a.unanswered([]bus.Event{e}, d); len(got) != left {
			t.Errorf("a send that is %s: %d left unanswered, want %d", status, len(got), left)
		}
	}
}

// Asking the model whether it answers leaves nothing in the conversation.
func TestAProbeIsNotPartOfTheConversation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-test","stop_reason":"end_turn",
"content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "k-test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	a := replyTestAgent(t)
	m, err := NewMainModelSession(MainModelConfig{Provider: "anthropic", Model: "claude-test", MaxTokens: 100}, nil, a.store, "a", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.ProcessMessageWithheld(context.Background(), "good morning", nil, nil); err != nil {
		t.Fatal(err)
	}
	before := len(m.session.GetHistory().Messages)
	if err := m.Probe(context.Background(), laneProbePrompt); err != nil {
		t.Fatal(err)
	}
	if after := len(m.session.GetHistory().Messages); before == 0 || after != before {
		t.Errorf("%d messages before the probe, %d after", before, after)
	}
}

// Once the model is down nothing is "on it" any more.
func TestAnOutageStopsTheOnItMessages(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	l, stopped := r.a.laneSet(), 0
	l.mu.Lock()
	l.queues["slow"] = &laneQueue{key: "slow", ack: func() { stopped++ }}
	l.mu.Unlock()
	l.goDown("no answer", false)
	l.mu.Lock()
	delete(l.queues, "slow")
	l.mu.Unlock()
	if stopped != 1 {
		t.Errorf("stopped %d times, want once", stopped)
	}
}

// A turn run again after a crash and then held back for want of the model did
// not start: that start is not counted towards giving its event up.
func TestATurnHeldBackAgainDoesNotCountAsAStart(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	proc().arm("claimed", 0)
	r.send(says(operatorChat, "one question"))
	eventually(t, "it died", proc().dead.Load)
	starts := func() int {
		evs, _, err := r.st.OpenLanes("a")
		if err != nil || len(evs) != 1 {
			t.Fatalf("%d events open (%v)", len(evs), err)
		}
		return evs[0].Attempts
	}
	was := starts()
	boot := r.prepare
	r.prepare = func(a *Agent) { // the next session fails from its first turn
		if boot != nil {
			boot(a)
		}
		r.failOn("")
	}
	r.reboot()
	r.waitOut(true)
	eventually(t, "it is as it was", func() bool { return starts() == was })
}

// What another turn recorded in the second before this one began is that
// turn's, though the ledger shows it in this one's first second.
func TestASendRecordedJustBeforeIsTheOtherTurns(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	began := time.Now().Truncate(time.Second).Add(300 * time.Millisecond)
	if err := r.st.BeginTurnSend(store.TurnSend{ID: "theirs", BatchID: "the turn before", ChannelID: "wa", Chat: "a-client", Content: "the quote",
		CreatedAt: began.Add(-500 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "m-theirs", ChannelID: "a-client", ChannelType: "whatsapp", SenderID: "nexus",
		Direction: "outbound", Content: "the quote", CreatedAt: began}); err != nil {
		t.Fatal(err)
	}
	got, err := r.a.laneSet().sentDuring("this turn", began)
	if err != nil || len(got) != 0 {
		t.Errorf("taken for this turn's: %+v (%v)", got, err)
	}
}

// Half of a failed turn is tried by itself: it takes nothing else along, not
// even the other half.
func TestTheHalvesOfAFailedTurnDoNotJoinAgain(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	l := r.a.laneSet()
	b := &turnBatch{id: "whole"}
	for _, w := range []string{"a", "b", "c", "d"} {
		b.events = append(b.events, l.newWaiting(says(operatorChat, w), time.Now()))
	}
	if !l.inHalves(b, nil) {
		t.Fatal("not taken apart")
	}
	p := func(i int) *turnPart { return b.events[i].part }
	if p(0) == nil || p(0) != p(1) || p(2) == nil || p(2) != p(3) || p(0) == p(2) {
		t.Errorf("parts %p %p %p %p", p(0), p(1), p(2), p(3))
	}
}
