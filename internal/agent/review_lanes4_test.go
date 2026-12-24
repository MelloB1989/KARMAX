package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// Tests of an independent review of lanes at d66310d5. Each says what should
// hold; one that fails is a finding.

const (
	reviewOrder = "send the client the invoice"
	reviewStop  = "wait, do not send that invoice"
)

// withoutTheStop is the turns that were given the order and not the stop.
func withoutTheStop(prompts []string) (out []string) {
	for _, p := range prompts {
		if strings.Contains(p, reviewOrder) && !strings.Contains(p, reviewStop) {
			out = append(out, p)
		}
	}
	return out
}

// The model fails once over a burst whose end takes back its beginning.
func TestReviewARetryInHalvesKeepsTheStop(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	r.send(says(operatorChat, reviewOrder), says(operatorChat, "and book a table"), says(operatorChat, reviewStop), says(operatorChat, "thanks"))
	r.waitScreened(4)
	var failed atomic.Bool
	r.session.mu.Lock()
	r.session.fail = func(p string) error {
		if strings.Contains(p, reviewOrder) && failed.CompareAndSwap(false, true) {
			return errors.New("one bad moment")
		}
		return nil
	}
	r.session.mu.Unlock()
	release()
	r.waitIdle()
	if !failed.Load() {
		t.Fatal("the burst never failed")
	}
	if bad := withoutTheStop(r.session.turns()); len(bad) > 0 {
		t.Errorf("%d turn(s) were told to send and not that it was taken back:\n%s", len(bad), bad[0])
	}
}

// The same without lanes, for comparison: a turn each, in order.
func TestReviewTheStopWithTheSwitchOff(t *testing.T) {
	r := laneAgent(t, "", nil)
	r.send(says(operatorChat, reviewOrder), says(operatorChat, reviewStop))
	r.waitTurns(2)
	t.Logf("switch off: %d turn(s) had the order without the stop", len(withoutTheStop(r.session.turns())))
}

// The process dies twice under that burst, and its messages then run alone.
func TestReviewTurnsTakenApartAfterCrashesKeepTheStop(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	r.send(says(operatorChat, reviewOrder), says(operatorChat, reviewStop))
	r.waitScreened(2)
	release()
	again := r.session.hold()
	defer again()
	base := len(r.waitTurns(2))
	for n := range laneSoloAfter {
		if err := r.a.Stop(); err != nil {
			t.Fatal(err)
		}
		r.restart()
		r.waitTurns(base + n + 1)
	}
	if bad := withoutTheStop(r.session.turns()); len(bad) > 0 {
		t.Errorf("a turn was told to send and not that it was taken back:\n%s", bad[0])
	}
}

// The stop arrives while the turn runs, and the process ends under both.
func TestReviewARerunKnowsOfTheStopThatWaited(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.session.hold()
	defer release()
	r.send(says(operatorChat, reviewOrder))
	r.waitTurns(1)
	r.send(says(operatorChat, reviewStop))
	r.waitScreened(1)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.restart()
	if p := r.waitTurns(2)[1]; strings.Contains(p, reviewOrder) && !strings.Contains(p, reviewStop) {
		t.Errorf("the rerun is told to send, and not of the stop on disk:\n%s", p)
	}
}

// cutSender is a harness whose turns may end with calls made, and late.
type cutSender struct {
	mu            sync.Mutex
	running, most int
	prompts       []string
	turn          func(ctx context.Context, prompt string) (HarnessTurn, error)
}

func (s *cutSender) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.mu.Lock()
	s.running++
	s.most = max(s.most, s.running)
	s.prompts = append(s.prompts, p)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.running--; s.mu.Unlock() }()
	return s.turn(ctx, p)
}

func (s *cutSender) turns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

func shellCalls(n int) []HarnessToolCall {
	in, _ := json.Marshal(map[string]any{"command": "make things"})
	out := make([]HarnessToolCall, n)
	for i := range out {
		out[i] = HarnessToolCall{Name: "Bash", Input: in}
	}
	return out
}

// withFallback is the brain as the runtime wires it: a session, and a model
// behind it that answers.
func withFallback(s HarnessSender) Brain {
	return NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		return "from the fallback", nil, nil
	}})
}

// Two webhooks. The first runs past its limit after 24 calls; the second must
// not be on the session with it, and has its own whole turn.
func TestReviewAWebhookPastItsLimitDoesNotCutTheNext(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	s := &cutSender{turn: func(_ context.Context, p string) (HarnessTurn, error) {
		time.Sleep(50 * time.Millisecond)
		if strings.Contains(p, "first job") {
			return HarnessTurn{ToolCalls: shellCalls(24), TimedOut: true}, errors.New("turn timed out after 3m0s")
		}
		return HarnessTurn{Available: true, Text: "done"}, nil
	}}
	r.a.SetHarnessBrain(withFallback(s))
	one, two := hook("one", "first job"), hook("two", "second job")
	r.send(one, two)
	r.waitIdle()
	if s.most != 1 {
		t.Errorf("%d turns were on the session at once", s.most)
	}
	if got := r.statuses([]bus.Event{one, two}); got[store.TurnFailed] != 1 || got[store.TurnOK] != 1 || len(s.turns()) != 2 {
		t.Errorf("statuses %v in %d turns", got, len(s.turns()))
	}
}

// A lone background event cut off after it acted is not run again, so somebody
// has to hear of it.
func TestReviewACutOffWebhookIsRunAgainOrTold(t *testing.T) {
	for _, calls := range []int{1, 24} {
		t.Run(fmt.Sprintf("%d calls", calls), func(t *testing.T) {
			var h heard
			r := laneAgent(t, "0s", h.listen)
			s := &cutSender{turn: func(context.Context, string) (HarnessTurn, error) {
				return HarnessTurn{ToolCalls: shellCalls(calls)}, errors.New("harness exited mid-turn")
			}}
			r.a.SetHarnessBrain(withFallback(s))
			r.send(hook("two", "second job"))
			r.waitIdle()
			notes, err := r.st.ListNotifications(5)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.turns()) < 2 && len(h.all()) == 0 && len(notes) == 0 {
				t.Errorf("after %d turn(s) it is closed, and the operator heard nothing", len(s.turns()))
			}
		})
	}
}

// The same without lanes, for comparison: this is how it is today.
func TestReviewACutOffWebhookWithTheSwitchOff(t *testing.T) {
	var h heard
	r := laneAgent(t, "", h.listen)
	s := &cutSender{turn: func(context.Context, string) (HarnessTurn, error) {
		return HarnessTurn{ToolCalls: shellCalls(1)}, errors.New("harness exited mid-turn")
	}}
	r.a.SetHarnessBrain(withFallback(s))
	r.send(hook("two", "second job"))
	eventually(t, "it ran", func() bool { return len(s.turns()) == 1 })
	time.Sleep(300 * time.Millisecond)
	notes, _ := r.st.ListNotifications(5)
	t.Logf("switch off: %d turn(s), told %q, %d notification(s)", len(s.turns()), h.all(), len(notes))
}

// A turn over two messages is closed as failed, and then finishes late.
func TestReviewALateAnswerEndsWhatWasSaidToBeLeft(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", h.listen)
	var late func(HarnessTurn)
	s := &cutSender{turn: func(ctx context.Context, p string) (HarnessTurn, error) {
		if late == nil && strings.Contains(p, "part one") {
			late = LateReplyFrom(ctx)
			return HarnessTurn{ToolCalls: shellCalls(2), TimedOut: true}, errors.New("turn timed out after 3m0s")
		}
		return HarnessTurn{Available: true, Text: "fine"}, nil
	}}
	release := r.busyWith()
	r.a.SetHarnessBrain(withFallback(s))
	r.send(says(operatorChat, "part one"), says(operatorChat, "part two"))
	r.waitScreened(2)
	release()
	r.waitTurns(1)
	r.waitIdle()
	if got := h.all(); len(got) == 0 || !strings.Contains(got[0], "part two") {
		t.Fatalf("told %q after %d turns, late %v, sent %q", got, len(s.turns()), late != nil, r.chats.all())
	}
	if late == nil {
		t.Fatal("no late handler")
	}
	late(HarnessTurn{Available: true, Text: "Both parts are finished."})
	if got := r.ledger(operatorChat); len(got) != 1 {
		t.Fatalf("the late answer: %q", got)
	}
	r.send(says(operatorChat, "do it"))
	r.waitIdle()
	ps := s.turns()
	if p := ps[len(ps)-1]; strings.Contains(p, "failed part-way") && !strings.Contains(p, "Both parts are finished") {
		t.Errorf("the next turn is told it failed, and not that it finished:\n%s", p)
	}
}

// Without a fallback the calls a failed turn made must still count as made.
func TestReviewWhatRanCountsWithoutAFallback(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	s := &cutSender{turn: func(context.Context, string) (HarnessTurn, error) {
		return HarnessTurn{ToolCalls: shellCalls(2)}, errors.New("harness exited mid-turn")
	}}
	release := r.busyWith()
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	r.send(says(operatorChat, "part one"), says(operatorChat, "part two"))
	r.waitScreened(2)
	release()
	r.waitIdle()
	if n := len(s.turns()); n != 1 {
		t.Errorf("a turn that had run 2 commands was run again: %d turns", n)
	}
}

// Something else (a task, a person at the CLI) sends to the operator while a
// turn has the session. That is not the turn's answer.
func TestReviewAnotherCallersSendIsNotTheTurns(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	r.a.mu.Lock()
	r.a.allTools = []tools.Tool{&failingTool{boundTool: boundTool{name: "comms.send"}}}
	r.a.mu.Unlock()
	release := r.session.hold()
	r.send(says(operatorChat, "what did the bank say"))
	r.waitTurns(1)
	l := r.a.laneSet()
	id := l.currentTurn().id
	// As /api's tool call does it, on a context that is no turn's.
	if _, err := l.a.executeRecorded(context.Background(), r.a.allTools[0],
		map[string]any{"channel_id": "wa", "target": operatorChat, "content": "task 7 is finished"}); err != nil {
		t.Fatal(err)
	}
	if sends, _ := r.st.TurnSends(id); len(sends) != 0 {
		t.Errorf("on record as the turn's own: %+v", sends)
	}
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.restart()
	release()
	r.waitIdle()
	if n := len(r.session.turns()); n != 2 {
		notes, _ := r.st.ListNotifications(5)
		t.Errorf("the question ran %d time(s) and was never answered: %q; %d notice(s) %+v", n, r.chats.all(), len(notes), notes)
	}
}

// The notice says "do it" is enough. One message in between, or saying it in
// the app, must not lose what it is about.
func TestReviewDoItStillKnowsWhat(t *testing.T) {
	for _, how := range []string{"at once", "after another message", "in the app"} {
		t.Run(how, func(t *testing.T) {
			r := laneAgent(t, "0s", (&heard{}).listen)
			r.sentAndFailed("zebra", posted("room", "order forty widgets"), posted("room", "zebra crossing"))
			r.recovered()
			if how == "after another message" {
				r.send(says(operatorChat, "what time is it"))
				r.waitIdle()
			}
			n := len(r.session.turns())
			if how == "in the app" {
				if _, err := r.a.Chat(context.Background(), "do it"); err != nil {
					t.Fatal(err)
				}
			} else {
				r.send(says(operatorChat, "do it"))
			}
			if p := r.waitTurns(n + 1)[n]; !inOrder(p, "order forty widgets", "Do not send these again", "the quote") {
				t.Errorf("the turn does not know what is meant, or what went out:\n%s", p)
			}
		})
	}
}

// Nobody works the lanes for a while, and a webhook keeps firing.
func TestReviewWhatWaitsIsBounded(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	defer r.busyWith()()
	const n = 1500
	refused := 0
	for i := range n {
		if err := r.a.Send(hook(fmt.Sprintf("t%d", i), "tick")); err != nil {
			refused++
		}
	}
	l := r.a.laneSet()
	l.mu.Lock()
	known := len(l.known)
	l.mu.Unlock()
	notes, _ := r.st.ListNotifications(5)
	if refused == 0 && known >= n && len(notes) == 0 {
		t.Errorf("%d events wait in memory, none refused and nobody told", known)
	}
}

// After a restart a message older than 15 minutes is given up, and said so. One
// held for hours by an outage is no fresher.
func TestReviewAMessageHeldForHoursIsNotActedOnAsNew(t *testing.T) {
	r := laneAgent(t, "0s", (&heard{}).listen)
	r.session.mu.Lock()
	r.session.err = errors.New("the model is down")
	r.session.mu.Unlock()
	e := says(operatorChat, "I am at the door, let me in")
	r.send(e)
	r.waitOut(true)
	n := len(r.session.turns())
	r.clock.advance(3 * time.Hour)
	r.session.mu.Lock()
	r.session.err = nil
	r.session.mu.Unlock()
	r.a.ModelBack()
	r.waitOut(false)
	r.waitIdle()
	if ps := r.session.turns(); len(ps) > n && !strings.Contains(strings.ToLower(ps[n]), "waited") {
		t.Errorf("run 3 hours later with no word of the wait:\n%s", ps[n])
	}
}
