package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// The first question fails while the next turn has the session, whose shell
// writes to the first one's chat. Those words are no answer to the question:
// whoever asked is told that it failed.
func TestReviewWordsOfTheNextTurnAreNotTheAnswer(t *testing.T) {
	t.Run("it writes to another chat", func(t *testing.T) { theNextTurnWritesTo(t, "a-client") })
	t.Run("it writes to the chat of the question", func(t *testing.T) { theNextTurnWritesTo(t, operatorChat) })
}

func theNextTurnWritesTo(t *testing.T, chat string) {
	t.Helper()
	h := &heard{}
	working, sent := make(chan struct{}), make(chan struct{})
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		a.SetOperatorChats([]string{operatorChat, "op2"})
	})
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		if p == laneProbePrompt {
			return "OK", nil, nil
		}
		close(working)
		<-sent
		return "", nil, errors.New("all models failed")
	}}))
	r.failOn("the first question")
	r.session.mu.Lock()
	r.session.during = func(p string) {
		if strings.Contains(own(p), "the second question") {
			r.shellSend(chat, "By the way: the roof is done.")
			close(sent)
		}
	}
	r.session.mu.Unlock()
	first := asks(operatorChat, "the first question")
	r.send(first)
	<-working
	r.send(asks("op2", "the second question"))
	eventually(t, "the first turn failed", func() bool { return r.statuses([]bus.Event{first})[store.TurnFailed] == 1 })
	r.waitIdle()
	if got := toldOf(h, "all models failed"); len(got) != 1 {
		t.Errorf("the first question failed, is not run again, and is told of in %q, want once (all: %q)", got, h.all())
	}
}

// The model is down and a call could not be written down: the turn may have
// acted and is not run again, and the operator hears of it.
func TestReviewATurnWithAnUnrecordedCallIsNotLostWithoutAWord(t *testing.T) {
	for name, evs := range map[string][]bus.Event{
		"a message of the operator": {says(operatorChat, "operator question about the roof")},
		"what a service sent":       {posted("elsewhere", "operator question about the roof")},
	} {
		t.Run(name, func(t *testing.T) {
			h := &heard{}
			r := laneAgent(t, "1ns", h.listen)
			r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
				if p != laneProbePrompt {
					if _, err := r.st.DB().Exec(`CREATE TRIGGER no_runs BEFORE INSERT ON turn_runs BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
						t.Error(err)
					}
					r.a.laneSet().acting(r.onlyTurn())()
				}
				return "", nil, errors.New("all models failed")
			}}))
			r.failOn("operator question", laneProbePrompt)
			r.send(evs...)
			eventually(t, "it is closed", func() bool { return r.statuses(evs)[store.TurnFailed] == 1 })
			r.waitIdle()
			if got := toldOf(h, "all models failed"); len(got) != 1 || strings.Contains(got[0], safeAgain) {
				t.Errorf("it is told of in %q, want once, and not as safe", got)
			}
		})
	}
}

// The first turn leaves a send to the next one and ends. The process dies
// before that one has ended.
func TestReviewASendLeftToATurnThatDiesIsToldOf(t *testing.T) {
	h := &heard{}
	released, quoted, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		onceReleased(a, func() {
			select {
			case <-released:
			default:
				close(released)
				<-quoted
			}
		})
	})
	t.Cleanup(func() { close(over) })
	r.session.mu.Lock()
	r.session.during = func(p string) {
		if strings.Contains(p, "operator question") {
			r.shellSend("a-client", quoteSent)
			close(quoted)
			<-over
		}
	}
	r.session.mu.Unlock()
	order := posted("elsewhere", "an order")
	r.send(order)
	<-released
	r.send(says(operatorChat, "operator question about the roof"))
	eventually(t, "the first turn is closed", func() bool { return r.statuses([]bus.Event{order})[store.TurnOK] == 1 })
	r.stop()
	time.Sleep(200 * time.Millisecond)
	r.session = &session{}
	r.boot()
	time.Sleep(3 * time.Second)
	if got := toldOf(h, quoteSent); len(got) != 1 {
		t.Errorf("the quote is told of in %q, want once (all: %q)", got, h.all())
	}
}

// As TestReviewWordsOfTheNextTurnAreNotTheAnswer, but the fallback has an answer:
// it goes out, whatever the next turn's shell wrote to that chat meanwhile.
func TestReviewWordsOfTheNextTurnDoNotHoldTheAnswerBack(t *testing.T) {
	for _, chat := range []string{"a-client", operatorChat} {
		t.Run("it writes to "+chat, func(t *testing.T) {
			working, sent := make(chan struct{}), make(chan struct{})
			r := laneAgent(t, "1ns", func(a *Agent) { a.SetOperatorChats([]string{operatorChat, "op2"}) })
			r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
				close(working)
				<-sent
				return "The answer is 42.", nil, nil
			}}))
			r.failOn("the first question")
			r.session.mu.Lock()
			r.session.during = func(p string) {
				if strings.Contains(own(p), "the second question") {
					r.shellSend(chat, "By the way: the roof is done.")
					close(sent)
				}
			}
			r.session.mu.Unlock()
			first := asks(operatorChat, "the first question")
			r.send(first)
			<-working
			r.send(asks("op2", "the second question"))
			eventually(t, "the first turn is closed", func() bool { return r.statuses([]bus.Event{first})[store.TurnRunning] == 0 })
			r.waitIdle()
			r.chats.mu.Lock()
			defer r.chats.mu.Unlock()
			if got := strings.Join(r.chats.sent, "\n"); !strings.Contains(got, "The answer is 42.") {
				t.Errorf("the answer never went out; what did: %q", got)
			}
		})
	}
}
