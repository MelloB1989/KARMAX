package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// One test for each row of the table in startsends.go, except the lanes', which
// is in internal/runtime/stopstart_test.go with whole stops and starts. A mail
// wrote to the question's chat while the question was in that state.
func TestWhatAStopWritesDownOfAMessageInEachState(t *testing.T) {
	type rig struct {
		*r10Rig
		e     bus.Event
		wrote func(turn string) // the mail's message, under this turn in the ledger
	}
	mailWrote := func(r rig) { r.wrote("mail") }
	atWork := func(r rig) *turnWork {
		run, end := context.WithCancel(context.Background())
		end()
		w := &turnWork{run: run, evt: r.e, started: time.Now(), older: map[string]bool{}}
		r.t.Cleanup(r.a.atWork(w))
		return w
	}
	stopped := func(r rig) { r.a.endTurns(time.Now()) }
	boxes := func(r rig, handler func(letter) *letter) *mailboxes {
		ctx, end := context.WithCancel(context.Background())
		r.t.Cleanup(end)
		m := newMailboxes(ctx, zap.NewNop(), nil)
		m.handler = handler
		r.a.boxes = m
		return m
	}
	// A worker of the chat that is at an earlier message until the test ends.
	busy := func(r rig) *mailboxes {
		in, out := make(chan struct{}), make(chan struct{})
		r.t.Cleanup(func() { close(out) })
		m := boxes(r, func(letter) *letter { close(in); <-out; return nil })
		first := says("op-1", "zero")
		first.ID = "zero"
		m.deliver(first)
		<-in
		return m
	}
	for name, c := range map[string]struct {
		stop   func(rig)
		row    string
		answer string // "" is no note
	}{
		"waiting in its chat's mailbox": {func(r rig) {
			busy(r).deliver(r.e)
			mailWrote(r)
			stopped(r)
		}, store.TurnRunning, answerNone},
		"taken out of it, its turn not begun": {func(r rig) {
			in, out := make(chan struct{}), make(chan struct{})
			r.t.Cleanup(func() { close(out) })
			boxes(r, func(letter) *letter { close(in); <-out; return nil }).deliver(r.e)
			<-in
			mailWrote(r)
			stopped(r)
		}, store.TurnRunning, answerNone},
		"resumed by a start, waiting again": {func(r rig) {
			if _, err := r.st.DB().Exec(`UPDATE agent_turns SET status = 'interrupted', finished_at = started_at`); err != nil {
				r.t.Fatal(err)
			}
			busy(r).deliverResumed(r.e, func() bool { return true })
			mailWrote(r)
			stopped(r)
		}, store.TurnInterrupted, answerNone},
		"put back after a stop cut it": {func(r rig) {
			w := atWork(r)
			w.modelAsked()
			mailWrote(r)
			if r.a.cutTurn(turnInput{work: w}, &turnFailure{err: context.Canceled}) == nil {
				r.t.Fatal("it was not put back")
			}
		}, store.TurnRunning, answerNone},
		"put back, a send in doubt": {func(r rig) {
			other := &turnWork{run: context.Background(), evt: accountEvent(false), started: time.Now()}
			r.t.Cleanup(r.a.atWork(other))
			other.modelAsked()
			w := atWork(r)
			w.modelAsked()
			r.wrote("")
			if r.a.cutTurn(turnInput{work: w}, &turnFailure{err: context.Canceled}) == nil {
				r.t.Fatal("it was not put back")
			}
		}, store.TurnRunning, answerNone},
		"arrived after the stop": {func(r rig) {
			ctx, end := context.WithCancel(context.Background())
			r.a.ctx, r.a.boxes = ctx, newMailboxes(ctx, zap.NewNop(), nil)
			end()
			stopped(r)
			if err := r.a.Send(r.e); err != nil {
				r.t.Fatal(err)
			}
			mailWrote(r)
		}, store.TurnRunning, answerNone},
		"at work, its model not asked": {func(r rig) {
			atWork(r)
			mailWrote(r)
			stopped(r)
		}, store.TurnRunning, answerNone},
		"at work, asked, its model not finished": {func(r rig) {
			atWork(r).modelAsked()
			r.wrote("mine")
			stopped(r)
		}, store.TurnFailed, ""},
		"at work, finished, no answer": {func(r rig) {
			w := atWork(r)
			w.modelAsked()
			mailWrote(r)
			w.modelDone()
			stopped(r)
		}, store.TurnFailed, ""},
		"at work, finished, answer in doubt": {func(r rig) {
			other := &turnWork{run: context.Background(), evt: accountEvent(false), started: time.Now()}
			joined := joinWork(r.st, &other.sends, other)
			r.t.Cleanup(joined)
			other.modelAsked()
			w := atWork(r)
			w.modelAsked()
			r.wrote("")
			w.modelDone()
			stopped(r)
		}, store.TurnFailed, ""},
		"at work, finished, answer counted": {func(r rig) {
			w := atWork(r)
			w.modelAsked()
			r.wrote("mine")
			w.modelDone()
			stopped(r)
		}, store.TurnRunning, answerGiven},
	} {
		for _, ledger := range []string{"1", ""} {
			if ledger == "" && c.row == store.TurnFailed || ledger == "" && (name == "put back after a stop cut it" || name == "put back, a send in doubt") {
				continue // with nothing written down of whose a send is, any counts
			}
			t.Run(name+", ledger "+ledger, func(t *testing.T) {
				r := rig{r10Rig: newR10(t, "openai", saysFine), e: says("op-1", "what is due today?")}
				t.Setenv("KARMAX_COMMS_SEND_ONCE", ledger)
				r.e.ID = "mine"
				r.wrote = func(turn string) {
					r.wentOut("o", "op-1", "Two invoices.", time.Now())
					if ledger != "" {
						r.inLedger("k", comms.SendRecord{Target: "op-1", Text: "Two invoices.", Turn: turn, State: comms.SendSent, At: time.Now()})
					}
				}
				row := r.journalled(r.e, time.Now())
				c.stop(r)
				if got := r.row("mine"); got != c.row {
					t.Fatalf("its row is %s, want %s", got, c.row)
				}
				raw, found, err := r.st.TurnNote("mine")
				if err != nil {
					t.Fatal(err)
				}
				var n answerNote
				if found {
					if err := json.Unmarshal([]byte(raw), &n); err != nil {
						t.Fatal(err)
					}
				}
				if found != (c.answer != "") || n.Answer != c.answer {
					t.Fatalf("its note is %q, want %q", raw, c.answer)
				}
				if c.answer == "" {
					return
				}
				if got := r.spokeAtStart(row, "op-1"); got != (c.answer == answerGiven) {
					t.Errorf("the next start takes it for answered: %v", got)
				}
				if err := r.st.FinishAgentTurn("mine", store.TurnOK, ""); err != nil {
					t.Fatal(err)
				}
				if _, found, _ := r.st.TurnNote("mine"); found {
					t.Error("the row is closed and its note is still there")
				}
			})
		}
	}
}

// Once a noted message's turn has begun again, what it sends is its answer, and
// what the chat had before is not.
func TestANoteDoesNotOutliveTheTurnThatBegins(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "")
	r := newR10(t, "openai", saysFine)
	e := says("op-1", "what is due today?")
	e.ID = "mine"
	row := r.journalled(e, time.Now())
	r.wentOut("before", "op-1", "Dana wants a review.", time.Now())
	r.a.noteAnswer(e, answerNone)
	r.a.noteBegins(e)
	if r.spokeAtStart(row, "op-1") {
		t.Error("what was there before it began again is taken for its answer")
	}
	r.wentOut("after", "op-1", "Two invoices.", time.Now())
	if !r.spokeAtStart(row, "op-1") {
		t.Error("the answer it then gave does not count")
	}
}

// A message that is put back and taken up again in the same process: its turn's
// beginning ends the note's word, or a crash after its answer would give another.
func TestANoteGoesAsItsTurnBeginsAgain(t *testing.T) {
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	r := newR10(t, "openai", func(string) (string, error) { asked <- struct{}{}; <-answer; return "fine", nil })
	ctx, end := context.WithCancel(context.Background())
	defer end()
	if err := r.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer r.a.Stop()
	defer close(answer)
	e := says("op-1", "what is due today?")
	e.ID = "mine"
	r.journalled(e, time.Now())
	r.a.noteAnswer(e, answerNone)
	if err := r.a.Send(e); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("its model was not asked")
	}
	raw, found, err := r.st.TurnNote("mine")
	if err != nil || !found || raw != "{}" {
		t.Errorf("its note is %q (%v, %v), want one that says nothing yet", raw, found, err)
	}
}

// Only what is not dealt with is listed as taken out of a mailbox.
func TestWhatWasTakenOutAndDealtWithIsNotUnfinished(t *testing.T) {
	ctx, end := context.WithCancel(context.Background())
	defer end()
	m := newMailboxes(ctx, zap.NewNop(), nil)
	in, out := make(chan struct{}), make(chan struct{})
	m.handler = func(letter) *letter { in <- struct{}{}; <-out; return nil }
	for _, id := range []string{"one", "two"} {
		e := says("op-1", id)
		e.ID = id
		m.deliver(e)
	}
	ids := func() (out []string) {
		for _, e := range m.unfinished() {
			out = append(out, e.ID)
		}
		return out
	}
	<-in
	if got := ids(); len(got) != 2 {
		t.Errorf("with one taken out: %q", got)
	}
	out <- struct{}{}
	<-in
	if got := ids(); len(got) != 1 || got[0] != "two" {
		t.Errorf("with one dealt with: %q", got)
	}
	out <- struct{}{}
	if !r10Wait(5*time.Second, func() bool { return len(ids()) == 0 }) {
		t.Errorf("with both dealt with: %q", ids())
	}
}
