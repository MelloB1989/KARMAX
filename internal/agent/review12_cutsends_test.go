package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Sends are not written down. What goes out while a cut turn is alone among its
// own agent's turns may still be somebody else's: another agent's turn, or a
// task's round, whose session sends as no turn at all.
func TestReview12SomebodyElseAtWorkIsNotOnlyAnotherTurnOfThisAgent(t *testing.T) {
	for _, name := range []string{"another agent's turn", "a task's round"} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			if name == "a task's round" {
				if _, err := r.st.CreateTask(store.Task{AgentID: "a", Title: "the invoice", Goal: "send it", Status: store.TaskWorking}); err != nil {
					t.Fatal(err)
				}
			} else {
				other := NewAgent(AgentDef{ID: "b", Provider: "openai", Model: "gpt-4o", RestartPolicy: RestartAlways}, bus.NewLog(r.st, "", zap.NewNop()), r.st,
					memory.NewManager("b", "b", t.TempDir(), r.st, zap.NewNop()), nil, nil, zap.NewNop())
				run, stop := context.WithCancel(context.Background())
				defer stop()
				beside := &turnWork{run: run, evt: says("someone", "send the invoice"), started: time.Now()}
				defer other.atWork(beside)()
				beside.modelAsked()
			}
			w := r.cutWork(says("op-1", "what is due today?"))
			r.wentOut("out-1", "client-1", "the invoice", time.Now())
			if r.a.cutAfterActing(w, nil, errors.New("cut")) {
				t.Error("the question did nothing and is not taken up again")
			}
			in := turnInput{events: []bus.Event{w.evt}, older: w.olderSends(), work: w}
			if done, _ := r.a.doneBy(in, w.since(), errors.New("cut")); len(done) > 0 {
				t.Errorf("told as done by the question: %q", done)
			}
		})
	}
}

// An event's turn writes to the chat a question was asked in, while that is
// thought about. The ledger has the send under the event's turn, or, when sends
// are not written down, the event's turn was at work beside it.
func TestReview12AnotherTurnsSendToTheQuestionsOwnChat(t *testing.T) {
	for _, name := range []string{"in the ledger", "not written down"} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			run, stop := context.WithCancel(context.Background())
			defer stop()
			beside := &turnWork{run: run, evt: accountEvent(false), started: time.Now()}
			defer r.a.atWork(beside)()
			beside.modelAsked()
			w := r.cutWork(says("op-1", "what is due today?"))
			now := time.Now()
			r.wentOut("out-1", "op-1", "Dana wants a review.", now)
			if name == "in the ledger" {
				r.inLedger("k", comms.SendRecord{Service: "whatsapp", Target: "op-1", Text: "Dana wants a review.", Turn: beside.evt.ID, State: comms.SendSent, At: now})
			}
			if r.a.cutAfterActing(w, nil, errors.New("cut")) {
				t.Error("the question did nothing and is not taken up again")
			}
		})
	}
}
