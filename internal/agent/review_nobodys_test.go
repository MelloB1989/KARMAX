package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// As TestASendOfNobodysTurnAnswersTheChat, while the turn after b has the
// session: a send on record as nobody's still answers the chat.
func TestReviewNobodysAnswerCountsWhileAnotherHasTheSession(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	began := time.Now().Truncate(time.Second)
	b, next := &turnBatch{id: "mine"}, &turnBatch{id: "next"}
	l.tookSession(b, began, r.a.sentInSecond(began))
	l.tookSession(next, began, r.a.sentInSecond(began))
	l.recordSend(&turnBatch{id: nobodysTurn}, "whatsapp", "ana", "", "Ana, the report is out.", false)(true)
	r.shellSend("ana", "Ana, the report is out.")
	if !r.a.answeredSince(b, "ana", began, nil) {
		t.Error("an answer on record as nobody's does not count: the chat hears it twice")
	}
}

// The operator speaks in a group, and the group's session answers with comms.send, which is on record as
// nobody's, while a turn of the operator's own chat has the agent's session. What the session
// says at its end is not sent after it.
func TestReviewAnotherCirclesOwnAnswerIsNotFollowedByASecond(t *testing.T) {
	const room, answer = "120363000000000001@g.us", "Ana, the report is out."
	for name, beside := range map[string]bool{"alone": false, "beside a turn of the operator": true} {
		t.Run(name, func(t *testing.T) {
			var h heard
			r := laneAgent(t, "0s", func(a *Agent) {
				withCircles(&h)(a)
				people, err := identity.NewPeople(identity.ModeOn, identity.New("", []string{operatorChat, review2Operator}), a.store, zap.NewNop())
				if err != nil {
					t.Fatal(err)
				}
				a.SetPeople(people)
				a.SetOperatorChats([]string{operatorChat, review2Operator})
			})
			s := &circleTurns{}
			begun, busy, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
			s.reply = func(_ context.Context, c circle.Circle, p string) (HarnessTurn, error) {
				if strings.Contains(p, "operator question") {
					close(busy)
					<-over
					return HarnessTurn{Available: true, Text: "ok"}, nil
				}
				if c.Own() {
					t.Errorf("the turn of another is the operator's own: %+v", c)
				}
				close(begun)
				if beside {
					<-busy
				}
				r.a.laneSet().recordSend(&turnBatch{id: nobodysTurn}, "whatsapp", room, "", answer, false)(true)
				r.shellSend(room, answer)
				return HarnessTurn{Available: true, Text: "I told Ana.",
					ToolCalls: []HarnessToolCall{{Name: "mcp__karmax__comms_send"}}}, nil
			}
			r.a.SetHarnessBrain(withFallback(s))
			asked := says(room, "is the report out?")
			for k, v := range map[string]any{"is_group": true, "audience": "group", "addressed_to_us": true,
				"sender_id": review2Operator, "sender_jid": review2Operator + "@s.whatsapp.net"} {
				asked.Payload[k] = v
			}
			r.send(asked)
			select {
			case <-begun:
			case <-time.After(10 * time.Second):
				t.Fatalf("its turn never began: %v, circle %+v, turns %+v, sent %q", r.statuses([]bus.Event{asked}), r.a.circleOf(asked), s.all(), r.chats.all())
			}
			if beside {
				own := says(operatorChat, "operator question")
				own.Payload["sender_id"], own.Payload["sender_jid"] = review2Operator, review2Operator+"@s.whatsapp.net"
				r.send(own)
			}
			eventually(t, "the turn is closed", func() bool { return r.statuses([]bus.Event{asked})[store.TurnOK] == 1 })
			close(over)
			r.waitIdle()
			if got := strings.Join(r.chats.all(), "\n"); strings.Contains(got, "I told Ana.") {
				t.Errorf("a second message followed the answer: %q", got)
			}
		})
	}
}
