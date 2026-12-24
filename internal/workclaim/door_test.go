package workclaim

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/work"
)

// A send in a turn that answers an event, but whose context lost the event
// on the way, is refused under test (and checked as the turn's live).
func TestASendThatLostItsEventIsRefused(t *testing.T) {
	r := reviewRig(t)
	r.arrive(r.item("e0"), "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	turn := comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoRoute, "q1"), "turn:1")
	release := comms.Carry(turn, "chat")
	defer release()
	sent := 0
	err := reviewSend(t, t.Context(), nil, &sent)
	if !errors.Is(err, comms.ErrNoEvent) || sent != 0 {
		t.Fatalf("err %v, sent %d", err, sent)
	}
	// A status notice to the same chat answers nothing and goes.
	err = comms.Guarded(t.Context(), comms.Outgoing{Service: "sim", Target: "chat", Text: "still on it", Producer: comms.ProducerStatus},
		func(context.Context) error { sent++; return nil })
	if err != nil || sent != 1 {
		t.Fatalf("status: err %v, sent %d", err, sent)
	}
}

// Spoke is a promise until the send is settled: a send that failed frees the
// event and today's route answers; one that went is an answer; one whose
// outcome is unknown is never sent again blindly.
func TestAnAnswerIsReservedThenSettled(t *testing.T) {
	r := reviewRig(t)
	r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	sent := 0
	ctx := comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoOwner, "q1"), "turn:o")
	if err := reviewSend(t, ctx, errors.New("provider down"), &sent); err == nil {
		t.Fatal("no failure")
	}
	if row, _ := r.storedRow("q1"); row.Spoke != "" || row.Who != WhoRoute || row.Fails != 1 || len(r.routed) != 1 {
		t.Fatalf("failed: row %+v, routed %q", row, r.routed)
	}
	route := comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoRoute, "q1"), "turn:r")
	if err := reviewSend(t, route, nil, &sent); err != nil || sent != 1 {
		t.Fatalf("today's route: %v, sent %d", err, sent)
	}
	if row, _ := r.storedRow("q1"); row.Spoke != WhoRoute || row.Sending {
		t.Fatalf("sent: row %+v", row)
	}

	r.arrive(r.owned("e1", task), "q2", Arrival{Person: true, Chat: "conv:wa:g"})
	ctx = comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoOwner, "q2"), "turn:o")
	_ = comms.Guarded(ctx, comms.Outgoing{Service: "sim", Target: "chat", Text: "an answer"}, func(context.Context) error {
		return context.DeadlineExceeded
	})
	if row, _ := r.storedRow("q2"); row.Spoke != WhoOwner || !row.Unknown || row.Sending {
		t.Fatalf("unknown: row %+v", row)
	}
	if r.may("q2", WhoRoute) {
		t.Error("today's route may answer what may already have reached the person")
	}
}

// A process that dies between the reservation and the settling: with no
// ledger to look in, nobody sends again and the operator is told once.
func TestAnAnswerWhoseProcessDiedIsNotSentTwice(t *testing.T) {
	r := reviewRig(t)
	r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	ctx := comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoOwner, "q1"), "turn:o")
	func() {
		defer func() { _ = recover() }()
		_ = comms.Door(ctx, comms.Exit{Way: comms.WayMessage, Target: "chat", Text: "an answer"}, func(context.Context) error {
			panic("the process dies here; nothing is settled")
		})
	}()
	if row, _ := r.storedRow("q1"); !row.Sending {
		t.Fatalf("row %+v", row)
	}
	r.tick(3 * time.Minute)
	r.tick(3 * time.Minute)
	row, _ := r.storedRow("q1")
	if row.Sending || !row.Unknown || len(r.pages) != 1 || len(r.routed) != 0 || r.may("q1", WhoRoute) {
		t.Fatalf("row %+v, pages %q, routed %q", row, r.pages, r.routed)
	}
}

// A burst answered in one message: every event it names is settled, the
// owner's too when the owner had not answered it.
func TestABurstsAnswerSettlesEveryEvent(t *testing.T) {
	r := reviewRig(t)
	r.wire = func(o work.Owner) bool { return o.Kind != work.Fleet }
	r.restart()
	r.arrive(r.owned("e0-fleet", fleet), "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	r.arrive(r.owned("e0", task), "q2", Arrival{Person: true, Chat: "conv:wa:g"})
	sent := 0
	if err := reviewSend(t, comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoRoute, "q1", "q2"), "turn:r"), nil, &sent); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"q1", "q2"} {
		if row, _ := r.storedRow(q); row.Spoke != WhoRoute || row.Sending {
			t.Errorf("%s: %+v", q, row)
		}
	}
	if r.may("q2", WhoOwner) {
		t.Error("the owner may answer what the burst's answer settled")
	}
}

// What an orchestrator-owned matter really gets: its arrivals are worked by
// the turn they arrive in, which is the owner's own; nothing is given to an
// owner and nothing waits. Its row names today's route, so a second speaker
// (a loop beside the router) is held back at the wire.
func TestAnOrchestratorsMatterWritesNoOwnerRow(t *testing.T) {
	r := reviewRig(t)
	r.wire = func(o work.Owner) bool { return o.Kind == work.Orchestrator }
	r.restart()
	it := r.owned("e0", work.Actor{Kind: work.Orchestrator, Session: "main/a"})
	d := r.arrive(it, "q1", Arrival{Person: true, Chat: "conv:wa:g"})
	if d.Role != Works {
		t.Fatalf("%+v", d)
	}
	if row, _ := r.storedRow("q1"); row.Who != WhoRoute {
		t.Fatalf("row %+v", row)
	}
	if len(r.given) != 0 {
		t.Fatalf("given %s", r.to())
	}
	sent := 0
	for _, turn := range []string{"turn:a", "turn:b"} {
		_ = reviewSend(t, comms.AnsweringIn(comms.AnsweringFor(t.Context(), WhoRoute, "q1"), turn), nil, &sent)
	}
	if sent != 1 {
		t.Fatalf("two speakers sent %d answers", sent)
	}
}
