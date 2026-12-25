package agent

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// lateRig is a lane agent whose session runs out of time and then finishes
// with late while it closes; send, when set, replaces the chat send.
func lateRig(t *testing.T, late HarnessTurn, send func(target, text string) error) (*laneRig, *heard, *timedOut) {
	h := &heard{}
	r := laneAgent(t, "0s", func(a *Agent) {
		h.listen(a)
		if send != nil {
			a.SetCommsSend(func(_, target, text string) error { return send(target, text) })
		}
	})
	t.Cleanup(func() {
		_ = r.a.Stop()
		r.a.laneSet().wait(5 * time.Second)
	})
	s := &timedOut{down: true, late: &late}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	return r, h, s
}

// settled waits until the message is closed one way or another, or a minute
// of probes has passed.
func (r *laneRig) settledOrProbed(e bus.Event) map[string]int {
	for range 20 {
		st := r.statuses([]bus.Event{e})
		if st[store.TurnOK]+st[store.TurnFailed] > 0 {
			break
		}
		r.clock.advance(laneProbeMax)
		time.Sleep(20 * time.Millisecond)
	}
	return r.statuses([]bus.Event{e})
}

// A late answer is heard, and its send to the chat fails. The message must
// not be closed with nobody answered and nobody told.
func TestReviewRanOut3ALateAnswerThatCouldNotBeSentIsNotLost(t *testing.T) {
	for name, evt := range map[string]func() bus.Event{
		"the operator":  func() bus.Event { return says(operatorChat, "alpha") },
	} {
		t.Run(name, func(t *testing.T) {
			r, h, s := lateRig(t, HarnessTurn{Available: true, Text: "the late answer"},
				func(string, string) error { return errors.New("bridge down") })
			e := evt()
			r.send(e)
			st := r.settledOrProbed(e)
			told := false
			for _, m := range h.all() {
				if strings.Contains(m, "alpha") || strings.Contains(m, "the late answer") || strings.Contains(m, "couldn't") {
					told = true
				}
			}
			if !told && s.times() < 2 {
				t.Errorf("answer not delivered, nobody told, not run again: statuses %v, heard %q, runs %d", st, h.all(), s.times())
			}
		})
	}
}

// The session finishes the turn late with nothing to say and nothing done.
// The person's message has no answer: it must not be closed silently.
func TestReviewRanOut3AnEmptyLateAnswerIsNotTakenForAnAnswer(t *testing.T) {
	for name, late := range map[string]HarnessTurn{
		"empty":               {Available: true},
		"only a reminder set": {Available: true, ToolCalls: []HarnessToolCall{{Name: "reminder.add", Input: []byte(`{"text":"x"}`)}}},
	} {
		for who, evt := range map[string]func() bus.Event{
			"the operator":  func() bus.Event { return says(operatorChat, "alpha") },
		} {
			t.Run(fmt.Sprintf("%s/%s", name, who), func(t *testing.T) {
				r, h, s := lateRig(t, late, nil)
				e := evt()
				r.send(e)
				st := r.settledOrProbed(e)
				r.chats.mu.Lock()
				sent := append([]string(nil), r.chats.sent...)
				r.chats.mu.Unlock()
				if len(sent) == 0 && len(h.all()) == 0 && s.times() < 2 {
					t.Errorf("closed with no answer, no notice, no second run: statuses %v", st)
				}
			})
		}
	}
}
