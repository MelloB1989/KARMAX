package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// endsWith is a session whose turn ends with a result in time, or late.
type endsWith struct {
	when string // "in time", "as its session closes" or "after the call"
	with HarnessTurn
	runs atomic.Int32
	gave chan struct{} // closed once a result after the call was handled
}

func (s *endsWith) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	if strings.HasPrefix(p, "SYSTEM: Your last reply") {
		return s.with, nil // asked once more in the same turn, it says no more
	}
	if s.runs.Add(1) > 1 {
		return HarnessTurn{Available: true, Text: "run again"}, nil
	}
	late := LateReplyFrom(ctx)
	switch s.when {
	case "in time":
		return s.with, nil
	case "as its session closes":
		late(s.with)
	case "after the call":
		go func() {
			defer close(s.gave)
			time.Sleep(300 * time.Millisecond)
			late(s.with)
		}()
	}
	return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
}

// However late a turn ends, the operator's message is closed as answered only
// when the chat has the answer. Else there is one notice, and no second run.
func TestAMessageIsClosedAsAnsweredOnlyWhenTheChatHasIt(t *testing.T) {
	reminder := []HarnessToolCall{{Name: "reminder.add", Input: []byte(`{"text":"x"}`)}}
	for _, when := range []string{"in time", "as its session closes", "after the call"} {
		for name, c := range map[string]struct {
			with   HarnessTurn
			refuse error
			ok     bool
			notice string
		}{
			"an answer":                     {with: HarnessTurn{Available: true, Text: "the answer"}, ok: true},
			"an answer the chat has":        {with: HarnessTurn{Available: true, Text: "the answer"}, refuse: comms.ErrDuplicateSend, ok: true},
			"an answer that cannot be sent": {with: HarnessTurn{Available: true, Text: "the answer"}, refuse: errors.New("bridge down"), notice: "the answer"},
			"a reminder and no words":       {with: HarnessTurn{Available: true, ToolCalls: reminder}, notice: "reminder"},
			"nothing":                       {with: HarnessTurn{Available: true}, notice: "do it"},
		} {
			t.Run(when+"/"+name, func(t *testing.T) {
				h := &heard{}
				r := laneAgent(t, "0s", func(a *Agent) {
					h.listen(a)
					if c.refuse != nil {
						a.SetCommsSend(func(_, _, _ string) error { return c.refuse })
					}
				})
				s := &endsWith{when: when, with: c.with, gave: make(chan struct{})}
				r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
				e := says(operatorChat, "alpha")
				r.send(e)
				r.waitIdle()
				if when == "after the call" {
					<-s.gave
				}
				if n := s.runs.Load(); n != 1 {
					t.Errorf("run %d times", n)
				}
				said, st := h.all(), r.statuses([]bus.Event{e})
				if when == "after the call" {
					// Told as failed by then, with nothing in doubt: that stands
					// unless the answer arrives.
					if len(said) < 1 || len(said) > 2 || (len(said) == 2) != c.ok {
						t.Errorf("told %q", said)
					}
					return
				}
				if (st[store.TurnOK] == 1) != c.ok {
					t.Errorf("closed as %v", st)
				}
				if c.ok != (len(said) == 0) || len(said) > 1 {
					t.Fatalf("told %q", said)
				}
				if !c.ok && !strings.Contains(said[0], c.notice) {
					t.Errorf("told %q, want %q in it", said[0], c.notice)
				}
			})
		}
	}
}

// The operator asks for a message to somebody else. That it went is said in
// their own chat: the send to the other one is not their answer.
func TestASendToAnotherChatDoesNotAnswerTheOperator(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	r.a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		return "Told Ana.", []karmahelper.ToolCallRecord{{Name: "comms.send", Input: map[string]any{"to": "ana", "text": "hi"}}}, nil
	}})
	e := says(operatorChat, "tell Ana hi")
	r.send(e)
	r.waitIdle()
	if got := r.ledger(operatorChat); len(got) != 1 || !strings.Contains(got[0], "Told Ana.") {
		t.Errorf("the operator heard %q", got)
	}
}

// The process dies after a late answer was said and before its message was
// closed. The turn's own record of the send is enough: nothing is said again.
func TestAKillAfterALateAnswerWasSaidDoesNotAnswerAgain(t *testing.T) {
	for _, when := range []string{"as its session closes", "after the call"} {
		t.Run(when, func(t *testing.T) {
			var sends atomic.Int32
			r := laneAgent(t, "0s", func(a *Agent) {
				a.SetCommsSend(func(_, _, text string) error {
					if text == "the answer" {
						sends.Add(1)
					}
					return nil // there is no other record of it
				})
			})
			l := r.a.laneSet()
			disk := &mortal{laneStore: r.st}
			l.st = disk
			dead := make(chan struct{})
			l.step = func(at string) {
				if at == "send-closed" && !disk.dead.Swap(true) {
					close(dead)
				}
			}
			s := &endsWith{when: when, with: HarnessTurn{Available: true, Text: "the answer"}, gave: make(chan struct{})}
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
			e := says(operatorChat, "alpha")
			r.send(e)
			<-dead
			r.boot()
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
			r.waitIdle()
			if n, ran := sends.Load(), s.runs.Load(); n != 1 || ran != 1 {
				t.Errorf("said %d times, run %d times", n, ran)
			}
		})
	}
}

// ordered is a task owner that notes the order it is told things in.
type ordered struct {
	fakeOwner
	calls []string
}

func (o *ordered) HandOff(ctx context.Context, h Handoff) (HandoffResult, error) {
	o.mu.Lock()
	o.calls = append(o.calls, "hand-off")
	o.mu.Unlock()
	return o.fakeOwner.HandOff(ctx, h)
}

func (o *ordered) LateResult(id string, t HarnessTurn) {
	o.mu.Lock()
	o.calls = append(o.calls, "late result")
	o.mu.Unlock()
	o.fakeOwner.LateResult(id, t)
}

// A request that ends as its session closes is done, and no task starts on it.
// If the session had given it to a task, that one has the rest of the turn
// before the hand-off starts its round.
func TestARequestsLateEndIsKnownBeforeATaskStarts(t *testing.T) {
	for _, taken := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken %v", taken), func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			o := &ordered{}
			r.a.SetTaskOwner(o)
			r.a.SetHarnessBrain(NewHarnessBrain(senderFunc(func(ctx context.Context) (HarnessTurn, error) {
				if req := RequestFrom(ctx); taken {
					req.TakenBy("req-" + req.ID)
				}
				if !KeepsLateReply(ctx) {
					t.Error("the harness would not wait for the late answer")
				}
				LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: "the answer"})
				return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
			}), "k", "agent", nil))
			e := says(operatorChat, "write the report")
			r.send(e)
			r.waitIdle()
			o.mu.Lock()
			defer o.mu.Unlock()
			if got := strings.Join(o.calls, ", "); taken && got != "late result, hand-off" || !taken && got != "" {
				t.Errorf("the owner saw %q", got)
			}
			if n := len(r.ledger(operatorChat)); !taken && n != 1 {
				t.Errorf("answered %d times", n)
			}
		})
	}
}

type senderFunc func(ctx context.Context) (HarnessTurn, error)

func (f senderFunc) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	return f(ctx)
}
