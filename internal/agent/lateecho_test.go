package agent

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// A send made through the shell is recorded seconds later, from its echo. The
// record says when it was sent, so a turn that began in between does not take
// it for its own answer and stay silent.
func TestAnEchoOfTheLastTurnsSendIsNotThisTurnsAnswer(t *testing.T) {
	start := time.Now().Truncate(time.Second)
	for _, c := range []struct {
		name  string
		after time.Duration // from the turn's first second to the send
		own   bool
	}{
		{"sent before the turn began", -2 * time.Second, false},
		{"sent in the second it began", 0, false},
		{"sent during the turn", 3 * time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := replyTestAgent(t)
			if err := a.store.SaveChannelMessage(store.StoredChannelMessage{ID: "e", ChannelID: "op", ChannelType: "whatsapp",
				SenderID: comms.ProducerWacli, Direction: "outbound", Content: "by the shell", CreatedAt: start.Add(c.after)}); err != nil {
				t.Fatal(err)
			}
			if got := a.repliedSince("op", start, nil); got != c.own {
				t.Errorf("it counts as this turn's answer: %v", got)
			}
			l := newLanes(t.Context(), a, LaneConfig{}, a.store, wallClock{})
			rows, err := l.sentDuring("b", start.Add(300*time.Millisecond))
			if err != nil || (len(rows) == 1) != c.own {
				t.Errorf("it counts as sent by this turn: %v %v", rows, err)
			}
		})
	}
}

// The same in lanes: the echo arrives while the next turn thinks.
func TestAnEchoDuringTheNextTurnDoesNotSilenceIt(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	r.session.during = func(string) {
		sent := time.Now().Add(-2 * time.Second)
		if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: bus.NewEvent("x", "a", nil).ID, ChannelID: operatorChat,
			ChannelType: "whatsapp", SenderID: comms.ProducerWacli, Direction: "outbound", Content: "the last answer", CreatedAt: sent}); err != nil {
			t.Error(err)
		}
	}
	r.send(says(operatorChat, "and this?"))
	r.waitIdle()
	if got := r.chats.all(); len(got) != 1 {
		t.Fatalf("answers %q", got)
	}
}
