package agent

import (
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

func TestTheJudgeGetsTodaysAnswerAndDecides(t *testing.T) {
	a := replyTestAgent(t)
	a.SetOperatorChats([]string{"op-chat"})
	if !a.FromOperator(failedTurnEvent("op-chat")) || a.FromOperator(failedTurnEvent("other")) {
		t.Error("without a judge the chat decides")
	}
	var today []bool
	a.SetOperatorJudge(func(_ bus.Event, t bool) bool { today = append(today, t); return false })
	if a.FromOperator(failedTurnEvent("op-chat")) || a.FromOperator(failedTurnEvent("other")) {
		t.Error("the judge was not obeyed")
	}
	if len(today) != 2 || !today[0] || today[1] {
		t.Errorf("the judge was given %v", today)
	}
}

func TestAFailureNoticeGoesOnlyToTheOperatorsChat(t *testing.T) {
	never := func(bus.Event, bool) bool { return false }
	for name, c := range map[string]struct {
		chats []string
		chat  string
		judge func(bus.Event, bool) bool
		want  int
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
			a.SetOperatorJudge(c.judge)
			sent := recordSends(a)
			a.tellOperatorTurnFailed(failedTurnEvent(c.chat), time.Now().Add(-time.Second), errors.New("harness error"))
			if len(*sent) != c.want {
				t.Errorf("sent %v, want %d", *sent, c.want)
			}
		})
	}
}
