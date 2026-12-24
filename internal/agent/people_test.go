package agent

import (
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/identity"
	"go.uber.org/zap"
)

// unverified is a message whose chat and sender are whatever a caller wrote.
func unverified(evt bus.Event) bus.Event {
	evt.Payload["sender_unverified"] = true
	return evt
}

func TestAnUnverifiedSenderGetsNothingOfTheOperators(t *testing.T) {
	a := replyTestAgent(t)
	a.SetOperatorChats([]string{"op-chat"})
	sent := recordSends(a)
	evt := failedTurnEvent("op-chat")
	if !a.FromOperator(evt) {
		t.Fatal("a verified message in the operator's chat is theirs")
	}
	if _, _, ok := a.conversationThread(evt); !ok {
		t.Error("the operator's own thread is kept")
	}
	evt = unverified(evt)
	if a.FromOperator(evt) {
		t.Error("an unverified sender is the operator")
	}
	if _, _, ok := a.conversationThread(evt); ok {
		t.Error("stored in the operator's conversation")
	}
	a.tellOperatorTurnFailed(turnInput{events: []bus.Event{evt}}, evt, time.Now().Add(-time.Second), errors.New("harness error"))
	if len(*sent) != 0 {
		t.Errorf("sent %v", *sent)
	}
}

func TestAFailureNoticeGoesOnlyToTheOperatorsChat(t *testing.T) {
	never, err := identity.NewPeople(identity.ModeOn, identity.New("", []string{"15550009999"}), replyTestAgent(t).store, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		chats  []string
		chat   string
		people *identity.People
		want   int
	}{
		"the operator's chat":                 {[]string{"op-chat"}, "op-chat", nil, 1},
		"no chat on the event":                {[]string{"op-chat"}, "", nil, 0},
		"somebody else's":                     {[]string{"op-chat"}, "other", nil, 0},
		"nothing configured":                  {nil, "any", nil, 0},
		"a colleague in a listed group":       {[]string{"op-chat"}, "op-chat", never, 0},
		"nothing configured, by sender: none": {nil, "any", never, 0},
	} {
		t.Run(name, func(t *testing.T) {
			a := replyTestAgent(t)
			a.SetOperatorChats(c.chats)
			a.SetPeople(c.people)
			sent := recordSends(a)
			a.tellOperatorTurnFailed(turnInput{events: []bus.Event{failedTurnEvent(c.chat)}}, failedTurnEvent(c.chat), time.Now().Add(-time.Second), errors.New("harness error"))
			if len(*sent) != c.want {
				t.Errorf("sent %v, want %d", *sent, c.want)
			}
		})
	}
}

func TestAnOperatorsChatIsTheirsOnItsOwnChannelOnly(t *testing.T) {
	a := replyTestAgent(t)
	a.AddOperatorChats("wa", "whatsapp", []string{"+15550001111", "15550001111@s.whatsapp.net"})
	a.AddOperatorChats("team", "slack", []string{"D0RAM"})
	for _, c := range []struct {
		channel, kind, chat string
		want                bool
	}{
		{"wa", "whatsapp", "15550001111@s.whatsapp.net", true},
		{"wa", "whatsapp", "15550001111:12@s.whatsapp.net", true},
		{"", "whatsapp", "15550001111", true},
		{"", "phone", "15550001111", true},
		{"wa-2", "whatsapp", "15550001111", false},
		{"hook", "webhook:generic", "15550001111", false},
		{"team", "slack", "D0RAM", true},
		{"other-team", "slack", "D0RAM", false},
		{"wa", "whatsapp", "D0RAM", false},
		{"wa", "whatsapp", "", false},
		{"", "", "15550001111", false},
	} {
		if got := a.IsOperatorChat(c.channel, c.kind, c.chat); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
}
