package workclaim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

// uptakeRig has one actor and owners whose state is what state says.
func uptakeRig(t *testing.T, state *Uptake) *rig {
	r := oneRig(t)
	r.uptake = func(context.Context, work.Item, string, time.Time) Uptake { return *state }
	r.restart()
	return r
}

// An owner that has not taken a question up within the begin wait loses it
// to today's route at once, with why; it is told it came too late.
func TestAnOwnerThatHasNotBegunLosesAQuestion(t *testing.T) {
	state := NotBegun
	r := uptakeRig(t, &state)
	it := r.owned("e0", task)
	if d := r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"}); d.Role != Leaves {
		t.Fatalf("%+v", d)
	}
	r.tick(30 * time.Second)
	if len(r.routed) != 0 || r.who("q1") != WhoOwner {
		t.Fatalf("before the begin wait: routed %q", r.routed)
	}
	r.tick(31 * time.Second)
	if len(r.routed) != 1 || !strings.Contains(r.routed[0], "did not take it up within 1m0s") || r.who("q1") != WhoRoute || r.may("q1", WhoOwner) || !r.may("q1", WhoRoute) {
		t.Fatalf("after it: routed %q", r.routed)
	}
}

// An owner that has begun and still runs keeps the question for the whole
// answer wait; one that stops without answering loses it then.
func TestAWorkingOwnerKeepsAQuestion(t *testing.T) {
	state := Working
	r := uptakeRig(t, &state)
	r.answer = 10 * time.Minute // the long wait, as KARMAX_WORK_ANSWER_WAIT can set it
	r.restart()
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	for range 5 {
		r.tick(time.Minute)
	}
	if len(r.routed) != 0 || r.who("q1") != WhoOwner {
		t.Fatalf("working: routed %q", r.routed)
	}
	if row, _ := r.storedRow("q1"); !row.Begun || row.Given == 0 || row.Sent == "" {
		t.Errorf("row %+v", row)
	}
	state = NotBegun // its turn ended without an answer
	r.tick(time.Minute)
	if len(r.routed) != 1 || !strings.Contains(r.routed[0], "stopped without answering") {
		t.Fatalf("stopped: routed %q", r.routed)
	}

	state = Working
	r.arrive(it, "q2", Arrival{Person: true, Chat: "conv:wa:g"})
	r.tick(9 * time.Minute)
	if len(r.routed) != 1 {
		t.Fatalf("within the answer wait: routed %q", r.routed)
	}
	r.tick(2 * time.Minute)
	if len(r.routed) != 2 || !strings.Contains(r.routed[1], "did not answer in time") {
		t.Fatalf("past it: routed %q", r.routed)
	}
}

// A dead or full owner is known from its state: a question goes to today's
// route at arrival, not after a wait.
func TestADeadOrFullOwnerLosesAQuestionAtOnce(t *testing.T) {
	for _, state := range []Uptake{Gone, Full} {
		r := uptakeRig(t, &state)
		it := r.owned("e0", task)
		if d := r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"}); d.Role != Answers {
			t.Fatalf("%d: %+v", state, d)
		}
		if !r.may("q1", WhoRoute) || r.may("q1", WhoOwner) {
			t.Errorf("%d: the route may not answer", state)
		}
		// News that asks nothing still goes to the owner.
		if d := r.arrive(it, "n1", Arrival{}); d.Role != Leaves {
			t.Errorf("%d, news: %+v", state, d)
		}
	}
}

// Without a state to go by, or with the begin wait off, only the clock
// decides, as before.
func TestWithoutAStateOnlyTheClockDecides(t *testing.T) {
	r := oneRig(t)
	r.answer = 10 * time.Minute // the long wait, as KARMAX_WORK_ANSWER_WAIT can set it
	r.restart()
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	r.tick(5 * time.Minute)
	if len(r.routed) != 0 {
		t.Fatalf("routed %q", r.routed)
	}
	r.tick(6 * time.Minute)
	if len(r.routed) != 1 {
		t.Fatalf("routed %q", r.routed)
	}
}

// Next is the earliest a promise needs the sweep, and Woken says when it
// came sooner.
func TestTheSweepWakesAtTheEarliestPromise(t *testing.T) {
	state := NotBegun
	r := uptakeRig(t, &state)
	if !r.Next().IsZero() {
		t.Fatalf("next %s", r.Next())
	}
	it := r.owned("e0", task)
	r.arrive(it, "n1", Arrival{})
	select {
	case <-r.Woken():
	default:
		t.Fatal("not woken")
	}
	if got, want := r.Next().Unix(), r.clock.Now().Add(takeUp).Unix(); got != want {
		t.Errorf("news: next %d, want %d", got, want)
	}
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	if got, want := r.Next().Unix(), r.clock.Now().Add(beginWait).Unix(); got != want {
		t.Errorf("question: next %d, want %d", got, want)
	}
	r.tick(beginWait)
	if got, want := r.Next().Unix(), r.clock.Now().Add(takeUp-beginWait).Unix(); len(r.routed) != 1 || got > want {
		t.Errorf("after the sweep: routed %q, next %d, want at most %d", r.routed, got, want)
	}
}

func (r *rig) who(event string) string {
	row, err := r.storedRow(event)
	if err != nil {
		r.t.Fatal(err)
	}
	return row.Who
}

// Two turns of today's route on one event (the router's and a loop beside
// it) are two answers: the first may send again, the second may not.
func TestOneTurnOfTodaysRouteAnswers(t *testing.T) {
	r := oneRig(t)
	r.wire = func(work.Owner) bool { return false }
	r.restart()
	it := r.owned("e0", fleet) // outside the send: today's route has its questions
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	if r.who("q1") != WhoRoute || !r.may("q1", WhoRoute+"#router") || !r.may("q1", WhoRoute+"#router") {
		t.Fatal("the first turn may not send")
	}
	ok, by, _, err := r.Speak(t.Context(), "q1", WhoRoute+"#loop:gchat", "")
	if err != nil || ok || !strings.Contains(by, "another turn") {
		t.Fatalf("the second turn: ok %v by %q err %v", ok, by, err)
	}
}

// When today's route took a question over, the owner's own late answer is
// not thrown away: it is kept on the matter's record, once.
func TestAnOwnersLateAnswerGoesToTheMattersRecord(t *testing.T) {
	state := NotBegun
	r := uptakeRig(t, &state)
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	r.tick(61 * time.Second)
	if r.who("q1") != WhoRoute {
		t.Fatal("today's route did not take it over")
	}
	for range 2 {
		if ok, _, _, _ := r.Speak(t.Context(), "q1", WhoOwner+"#turn:o", "the invoice was paid on the 3rd"); ok {
			t.Fatal("the owner may still answer")
		}
	}
	notes, err := r.rec.Notes(t.Context(), work.NoteQuery{Item: it.ID})
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0].Text, "the invoice was paid on the 3rd") {
		t.Fatalf("notes %+v, err %v", notes, err)
	}
}
