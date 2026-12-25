package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// The session is given up on at its time limit and stopped, so it ends its turn
// with an error. The fallback has the event when KARMAX stops: nobody answered
// it, so it must not be closed as answered.
func TestReviewStopErrAfterATimeoutThenAStop(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the per-message path; a lane hands its fallback no late reply (TestReviewStopErrInALane, lanes9_failed_test.go)
	in := make(chan struct{}, 9)
	r := newCutRig(t, nil)
	r.a.SetHarnessBrain(NewHarnessBrain(sendFunc(func(ctx context.Context) (HarnessTurn, error) {
		go LateReplyFrom(ctx)(HarnessTurn{Available: true, Failed: true})
		time.Sleep(200 * time.Millisecond)
		return HarnessTurn{TimedOut: true, Unsure: true}, errors.New("harness turn timed out after 10m")
	}), "agent:a", "agent", &callBrain{f: func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-ctx.Done()
		return "", nil, ctx.Err()
	}}))
	r.mustStart()
	e := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "ci", "summary": "the build is red"})
	e.ID = "cut"
	if _, err := r.st.StartAgentTurn(store.AgentTurn{ID: "turn-cut", AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
		EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Send(e); err != nil {
		t.Fatal(err)
	}
	select {
	case <-in:
	case <-time.After(20 * time.Second):
		t.Fatal("the fallback was never asked")
	}
	r.stopProcess()
	if row, n := r.row("cut"), r.notices(); row == store.TurnOK {
		t.Errorf("closed as answered, though nobody answered: row %s, notices %q, told %q", row, n, r.told())
	}
}

// Given up on without a stop: what the session said before it was stopped is
// not the answer to the message.
func TestReviewStopErrOfATimedOutTurnIsNotSaid(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the per-message path; a lane hands its fallback no late reply (TestReviewStopErrInALane, lanes9_failed_test.go)
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		go LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: "Let me look at the", Failed: true})
		return "", nil, errors.New("harness turn timed out after 10m")
	})
	r.mustStart()
	r.say("op-1", "late", "hello")
	r.until("closed", func() bool { return r.row("late") != store.TurnRunning })
	time.Sleep(500 * time.Millisecond)
	for _, s := range r.told() {
		if strings.Contains(s, "Let me look at the") {
			t.Errorf("half a sentence went out as the answer: %q", r.told())
		}
	}
}

// A lane's turn that is stopped, with the waiting on and off.
func TestReviewStopErrInALane(t *testing.T) {
	for _, coalesce := range []string{"1ns", "5s"} {
		t.Run(coalesce, func(t *testing.T) {
			r := laneAgent(t, coalesce, nil)
			in, said := make(chan struct{}, 9), make(chan struct{}, 9)
			r.a.SetHarnessBrain(NewHarnessBrain(sendFunc(func(ctx context.Context) (HarnessTurn, error) {
				late := LateReplyFrom(ctx)
				in <- struct{}{}
				<-ctx.Done()
				go func() {
					late(HarnessTurn{Available: true, Text: "Let me look at the", Failed: true})
					said <- struct{}{}
				}()
				return HarnessTurn{}, ctx.Err()
			}), "k", "agent", nil))
			e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": operatorChat, "channel_type": "whatsapp",
				"karmax_channel_id": "wa", "sender_id": "p-op", "content": "hello", "message_id": "m1"})
			r.send(e)
			for i := 0; ; i++ {
				select {
				case <-in:
				case <-time.After(20 * time.Millisecond):
					if i > 500 {
						t.Fatal("no turn")
					}
					r.clock.advance(time.Second)
					continue
				}
				break
			}
			r.stop()
			select {
			case <-said:
			case <-time.After(20 * time.Second):
				t.Fatal("the late error was never handled")
			}
			if sent := r.chats.all(); len(sent) != 0 {
				t.Errorf("a stopped lane turn said %q", sent)
			}
			r.reboot()
			for i := 0; i < 500 && len(r.session.turns()) == 0; i++ {
				time.Sleep(20 * time.Millisecond)
				r.clock.advance(time.Second)
			}
			if n := len(r.session.turns()); n != 1 {
				t.Errorf("the next process ran it %d times", n)
			}
			t.Logf("said in all: %q", r.chats.all())
		})
	}
}
