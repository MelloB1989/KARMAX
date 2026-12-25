package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A lane's turn is stopped, and its session ends with an error and half a
// sentence before the turn returns. That is no answer: the next process
// answers the message, or somebody is told.
func TestReviewLanes9AStoppedSessionsErrorIsNoAnswer(t *testing.T) {
	for name, said := range map[string]string{"half a sentence": "Let me look at the", "nothing": ""} {
		for bundle, words := range map[string][]string{"one message": {"hello"}, "a bundle": {"hello", "and this too"}} {
			t.Run(name+", "+bundle, func(t *testing.T) {
				r := laneAgent(t, "0s", nil)
				in := make(chan struct{}, 9)
				release := r.busyWith()
				r.a.SetHarnessBrain(NewHarnessBrain(sendFunc(func(ctx context.Context) (HarnessTurn, error) {
					in <- struct{}{}
					<-ctx.Done()
					LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: said, Failed: true})
					return HarnessTurn{}, ctx.Err()
				}), "k", "agent", nil))
				var evs []bus.Event
				for _, w := range words {
					evs = append(evs, says(operatorChat, w))
				}
				r.send(evs...)
				r.waitScreened(len(evs))
				release()
				select {
				case <-in:
				case <-time.After(20 * time.Second):
					t.Fatal("no turn")
				}
				r.rebootStopped()
				r.waitIdle()
				notes, err := r.st.ListNotifications(20)
				if err != nil {
					t.Fatal(err)
				}
				again := 0
				for _, p := range r.session.turns() {
					if strings.Contains(p, "hello") {
						again++
					}
				}
				t.Logf("run again %d times, sent %q, notices %d %+v, statuses %v", again, r.chats.all(), len(notes), notes, r.statuses(evs))
				if again == 0 && len(notes) == 0 {
					t.Error("lost: not answered, not run again, and nobody is told")
				}
			})
		}
	}
}

// A turn given up at its time limit, whose session then ends with an error, has
// not finished: nobody is told that it has, and it stays open.
func TestReviewLanes9ALateErrorHasNotFinished(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", h.listen)
	var late func(HarnessTurn)
	s := &cutSender{turn: func(ctx context.Context, p string) (HarnessTurn, error) {
		if late == nil {
			late = LateReplyFrom(ctx)
			return HarnessTurn{ToolCalls: shellCalls(2), TimedOut: true}, errors.New("turn timed out")
		}
		return HarnessTurn{Available: true, Text: "ok"}, nil
	}}
	release := r.busyWith()
	r.a.SetHarnessBrain(withFallback(s))
	r.send(hook("two", "second job"))
	r.waitScreened(1)
	release()
	eventually(t, "told", func() bool { return len(h.all()) == 1 })
	r.waitIdle()
	late(HarnessTurn{Available: true, Failed: true})
	for _, got := range h.all() {
		if strings.Contains(got, "has finished after all") {
			t.Errorf("it ended with an error, and the operator is told: %q", got)
		}
	}
	r.send(says(operatorChat, "do it"))
	r.waitIdle()
	if ps := s.turns(); !strings.Contains(ps[len(ps)-1], "The open one above") {
		t.Errorf("no longer open, though it never finished:\n%s", ps[len(ps)-1])
	}
}
