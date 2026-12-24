package workclaim

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

func oneRig(t *testing.T) *rig {
	r := rigOn(t, filepath.Join(t.TempDir(), "w.db"))
	r.one = true
	r.wire = func(work.Owner) bool { return true }
	r.restart()
	return r
}

// A question on a matter whose owner can answer by other ways than KARMAX's
// send: today's route answers at once, and the owner gets it as news only.
func TestAQuestionToAnOwnerOutsideTheWire(t *testing.T) {
	r := oneRig(t)
	r.wire = func(o work.Owner) bool { return o.Kind == work.Orchestrator }
	r.restart()
	it := r.owned("e0", fleet)
	if d := r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"}); d.Role != Answers {
		t.Fatalf("%+v", d)
	}
	r.tick(time.Minute)
	r.tick(time.Minute)
	if len(r.given) != 1 || !r.given[0].m.Info || r.may("q1", WhoOwner) || !r.may("q1", WhoRoute) {
		t.Errorf("given %+v", r.given)
	}
}

func (r *rig) arrive(it work.Item, event string, a Arrival) Decision {
	a.Event, a.Log, a.Item = "w-"+event, event, it.ID
	if a.Handler.Kind == "" {
		a.Handler = main_
	}
	return r.Arrived(r.t.Context(), a)
}

// Delivered to the owner: today's route is silent, and stays so.
func TestDeliveredToTheOwnerTodaysRouteIsSilent(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	if d := r.arrive(it, "e1", Arrival{What: "a comment", Chat: "conv:gmail:x", From: "dana"}); d.Role != Leaves {
		t.Fatalf("%+v", d)
	}
	if v := r.Turn(t.Context(), "e1"); v != Silent {
		t.Fatalf("today's route: %s", v)
	}
	r.tick(time.Hour) // given (after settling), and over the limit
	r.tick(time.Hour)
	if r.to() != "task t1 event" || len(r.routed) != 0 {
		t.Fatalf("given %s, routed %q", r.to(), r.routed)
	}
	if v := r.Turn(t.Context(), "e1"); v != Silent {
		t.Errorf("after the owner took it up, today's route: %s", v)
	}
	if w := r.given[0].m.Words(); !strings.Contains(w, "No answer is expected") || !strings.Contains(w, "conv:gmail:x") {
		t.Errorf("the owner was told %q", w)
	}
}

// The owner cannot be reached, is not given it in time, is told an unsure one,
// or the event cannot wait: today's route acts, once, and names the owner.
func TestWhenTodaysRouteActs(t *testing.T) {
	for name, tc := range map[string]struct {
		a    Arrival
		fail error
		want string // in why today's route acts; "" when it acted at once
	}{
		"no way":     {Arrival{}, ErrNoWay, "task t1 could not be reached"},
		"not taken":  {Arrival{}, errBusy, "task t1 could not be reached"},
		"unsure":     {Arrival{Unsure: true}, nil, ""},
		"no answer":  {Arrival{Person: true}, errBusy, "task t1 did not answer in time"}, // the 2 minute answer wait ends before the busy owner is given up
		"operator's": {Arrival{FromOperator: true}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := oneRig(t)
			it := r.owned("e0", task)
			r.fail["task t1"] = tc.fail
			d := r.arrive(it, "e1", tc.a)
			first := r.Turn(t.Context(), "e1")
			for range 50 {
				r.restart()
				r.tick(2 * time.Minute)
			}
			if tc.want == "" && (first != Acts || d.Role != Answers) || tc.want != "" && d.Role != Leaves {
				t.Fatalf("at first today's route: %s, %+v", first, d)
			}
			if tc.want != "" && (len(r.routed) != 1 || !strings.Contains(r.routed[0], tc.want)) {
				t.Fatalf("routed %q", r.routed)
			}
			if tc.want == "" && len(r.routed) != 0 {
				t.Fatalf("routed again: %q", r.routed)
			}
			if v := r.Turn(t.Context(), "e1"); v != Acts {
				t.Errorf("at last today's route: %s", v)
			}
			if r.may("e1", WhoOwner) || !r.may("e1", WhoRoute) {
				t.Error("the wrong one may answer")
			}
			for _, g := range r.given {
				if g.m.Kind == Event && !g.m.Info && tc.want == "" {
					t.Errorf("the owner was given it to act on: %+v", g.m)
				}
			}
		})
	}
}

var errBusy = errBusyT{}

type errBusyT struct{}

func (errBusyT) Error() string { return "busy" }

// A person asks: the owner who answers in time is the one; the one after it
// is refused, and today's route never acts.
func TestTheOwnerAnswersOnce(t *testing.T) {
	r := oneRig(t)
	r.answer = 10 * time.Minute
	r.restart()
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g", Thread: "t9"})
	r.tick(time.Minute)
	r.tick(time.Minute)
	if r.to() != "task t1 event" {
		t.Fatalf("given %s", r.to())
	}
	if w := r.given[0].m.Words(); !strings.Contains(w, "An answer is expected") || !strings.Contains(w, "thread t9") {
		t.Errorf("told %q", w)
	}
	if !r.may("q1", WhoOwner+"#turn:1") || !r.may("q1", WhoOwner+"#turn:1") {
		t.Fatal("the owner may not answer")
	}
	r.tick(time.Hour)
	if r.may("q1", WhoRoute) || r.Turn(t.Context(), "q1") != Silent || len(r.routed) != 0 {
		t.Errorf("today's route answered as well: %q", r.routed)
	}
}

// The owner is late: it is told, and may not answer.
func TestTheLateOwnerIsTold(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	r.arrive(it, "q1", Arrival{Person: true})
	r.tick(time.Minute)
	r.tick(time.Minute) // given to the owner
	r.tick(15 * time.Minute)
	r.tick(time.Minute)
	if len(r.routed) != 1 || !r.may("q1", WhoRoute) || r.may("q1", WhoOwner) {
		t.Fatalf("routed %q", r.routed)
	}
	if r.to() != "task t1 event, task t1 late" {
		t.Errorf("given %s", r.to())
	}
}

// Two processes decide at once, again and again: one actor every time.
func TestTwoProcessesOneActor(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	other := New(r.rec, r.st, Options{Hands: r, Now: r.clock.Now, OneActor: true})
	for i := range 40 {
		ev := "e" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		var wg sync.WaitGroup
		var owner Decision
		var route Verdict
		wg.Add(2)
		go func() {
			defer wg.Done()
			owner = r.Arrived(context.Background(), Arrival{Event: ev, Item: it.ID, Handler: main_})
		}()
		go func() { defer wg.Done(); route = other.Claim(context.Background(), it.ID, ev, "", "nobody decided") }()
		wg.Wait()
		if (owner.Role == Leaves) == (route == Acts) {
			t.Fatalf("%s: owner %s, today's route %s", ev, owner.Role, route)
		}
	}
}

// With claims on and one actor off, nothing of this is written.
func TestWithoutOneActorNothingIsWritten(t *testing.T) {
	r := newRig(t)
	it := r.owned("e0", task)
	r.arrive(it, "e1", Arrival{})
	if v := r.Turn(t.Context(), "e1"); v != Acts {
		t.Errorf("%s", v)
	}
	rows, err := r.st.KVList(actorGroup)
	if err != nil || len(rows) != 0 {
		t.Errorf("%v %v", rows, err)
	}
}

func (r *rig) may(event, who string) bool {
	ok, _, _, err := r.Speak(r.t.Context(), event, who, "")
	return ok && err == nil
}

// Urgent, to an owner who answers through the send: it keeps it, for a short
// wait only; one outside the send never has it.
func TestAnUrgentEventHasAShortWait(t *testing.T) {
	r := oneRig(t)
	it := r.owned("e0", task)
	r.fail["task t1"] = errBusy
	if d := r.arrive(it, "u1", Arrival{Urgent: true}); d.Role != Leaves {
		t.Fatalf("%+v", d)
	}
	r.tick(time.Minute)
	if r.Turn(t.Context(), "u1") != Silent {
		t.Fatal("before the wait")
	}
	r.tick(2 * time.Minute)
	r.tick(time.Minute)
	if r.Turn(t.Context(), "u1") != Acts {
		t.Error("after the urgent wait, today's route does not act")
	}
	r.wire = func(work.Owner) bool { return false }
	r.restart()
	if d := r.arrive(it, "u2", Arrival{Urgent: true}); d.Role != Answers || r.Turn(t.Context(), "u2") != Acts {
		t.Errorf("an owner outside the send: %+v", d)
	}
}
