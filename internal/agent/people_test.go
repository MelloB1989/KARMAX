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
	for name, chats := range map[string][]string{"configured": {"op-chat"}, "nothing configured": nil} {
		a := replyTestAgent(t)
		a.SetOperatorChats(chats)
		sent := recordSends(a)
		evt := failedTurnEvent("op-chat")
		if !a.FromOperator(evt) {
			t.Fatalf("%s: a verified message in the operator's chat is theirs", name)
		}
		if _, _, ok := a.conversationThread(evt); !ok {
			t.Errorf("%s: the operator's own thread is kept", name)
		}
		evt = unverified(evt)
		if a.FromOperator(evt) {
			t.Errorf("%s: an unverified sender is the operator", name)
		}
		if _, _, ok := a.conversationThread(evt); ok {
			t.Errorf("%s: stored in the operator's conversation", name)
		}
		a.tellOperatorTurnFailed(evt, time.Now().Add(-time.Second), errors.New("harness error"))
		if len(*sent) != 0 {
			t.Errorf("%s: sent %v", name, *sent)
		}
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
		"nothing configured, as before":       {nil, "any", nil, 1},
		"a colleague in a listed group":       {[]string{"op-chat"}, "op-chat", never, 0},
		"nothing configured, by sender: none": {nil, "any", never, 0},
	} {
		t.Run(name, func(t *testing.T) {
			a := replyTestAgent(t)
			a.SetOperatorChats(c.chats)
			a.SetPeople(c.people)
			sent := recordSends(a)
			a.tellOperatorTurnFailed(failedTurnEvent(c.chat), time.Now().Add(-time.Second), errors.New("harness error"))
			if len(*sent) != c.want {
				t.Errorf("sent %v, want %d", *sent, c.want)
			}
		})
	}
}
