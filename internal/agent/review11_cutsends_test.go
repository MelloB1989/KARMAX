package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// With lanes off each chat has a worker of its own. While a question in one chat
// is thought about, the turn of another chat writes to a client and ends well.
// The stop then cuts the question's turn, which did nothing: it is taken up
// again, and nobody is told that it had written to the client.
func TestReview11AnotherChatsSendIsNotTheCutTurns(t *testing.T) {
	var r *r10Rig
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r = newR10(t, "openai", func(p string) (string, error) {
		if strings.Contains(p, "send the invoice") {
			_ = r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "out-1", ChannelID: "client-1", ChannelType: "whatsapp",
				Direction: "outbound", Content: "the invoice"})
			return "Sent.", nil
		}
		entered <- struct{}{}
		<-release
		return "", context.Canceled
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := r.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.say("op-1", "question", "when is the roof done?"); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := r.say("op-2", "invoice", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { return r.row("invoice") == store.TurnOK }) {
		t.Fatal("the other chat's turn did not end")
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = r.a.Stop() }()
	r10Wait(time.Second, func() bool { return r.a.Status() != StatusRunning })
	close(release)
	<-stopped
	time.Sleep(300 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.row("question"); st != store.TurnRunning {
		t.Errorf("the question did nothing and is closed as %q: nobody answers it. The operator is told %q", st, r.told)
	}
}

// The turn before wrote to a client in the second this one began. This one's
// model is asked a moment later, in another second, and older is then replaced
// by what was on record in that one (handleTurn): the first second's send is
// still the turn before's.
func TestReview11TheTurnBeforesSendIsNotTheCutTurns(t *testing.T) {
	r := laneAgent(t, "", nil)
	run, stop := context.WithCancel(context.Background())
	stop()
	started := time.Now().Add(-3 * time.Second)
	if err := r.a.store.SaveChannelMessage(store.StoredChannelMessage{ID: "before", ChannelID: "client-1", ChannelType: "whatsapp",
		Direction: "outbound", Content: "the invoice", CreatedAt: started}); err != nil {
		t.Fatal(err)
	}
	w := &turnWork{run: run, evt: says(operatorChat, "one"), started: started, older: r.a.sentInSecond(started)}
	w.modelAsked()
	if r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Fatal("counted while the turn still has its first list")
	}
	w.sentBefore(r.a.sentInSecond(started.Add(2 * time.Second).Truncate(time.Second))) // as handleTurn does
	if r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Error("what was sent before the turn began counts as its own, so it is not run again")
	}
}

// A send its own calls do not show, to another of the operator's chats than the
// one that asked, or by a turn that nobody's message began: run again, it goes
// out twice.
func TestReview11ASendToAnotherOfTheOperatorsChatsCounts(t *testing.T) {
	for _, name := range []string{"another chat of theirs", "an event's turn"} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", func(string) (string, error) { return "fine", nil })
			run, stop := context.WithCancel(context.Background())
			stop()
			w := &turnWork{run: run, evt: accountEvent(false), started: time.Now().Add(-time.Second)}
			if name == "another chat of theirs" {
				w.evt = says("op-1", "remind me in the other chat")
			}
			w.modelAsked()
			if r.a.cutAfterActing(w, nil, errors.New("cut")) {
				t.Fatal("nothing was sent yet")
			}
			if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "out-1", ChannelID: "op-2", ChannelType: "whatsapp",
				Direction: "outbound", Content: "The roof is due today."}); err != nil {
				t.Fatal(err)
			}
			if !r.a.cutAfterActing(w, nil, errors.New("cut")) {
				t.Error("it wrote to the operator and would be run again: they get it twice")
			}
		})
	}
}
