package workclaim

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
)

// Third independent review of "one matter, one session" (24554542). Each test
// states what should hold and fails where it does not.

func review3Turn(t *testing.T, who, turn string, events ...string) context.Context {
	return comms.WithTurn(comms.AnsweringIn(comms.AnsweringFor(t.Context(), who, events...), turn), turn)
}

// "Tell both of them the meeting is at five": one turn, the same words, two
// people. The door never asks to whom a send goes.
func TestReview3OneTurnTellsTwoPeopleTheSame(t *testing.T) {
	r := reviewRig(t)
	ch := commstest.New("c", "fake")
	m := reviewManager(t, r, ch)
	ctx := review3Turn(t, WhoRoute, "turn:1", "q1")
	for _, who := range []string{"dana", "ravi"} {
		if err := m.SendContext(ctx, "c", who, "The meeting is at five."); err != nil {
			t.Errorf("%s hears nothing: %v", who, err)
		}
	}
}

// Two tool calls of one turn at the same time, to two people, in other words.
func TestReview3OneTurnTellsTwoPeopleAtOnce(t *testing.T) {
	reviewRig(t)
	ctx := review3Turn(t, WhoRoute, "turn:1", "q1")
	if err := comms.Door(ctx, comms.Exit{Way: comms.WayMessage, Target: "dana", Text: "yes, at five"}, func(context.Context) error {
		if err := comms.Door(ctx, comms.Exit{Way: comms.WayMessage, Target: "ravi", Text: "dana comes at five"}, func(context.Context) error { return nil }); err != nil {
			t.Errorf("ravi hears nothing while dana's message is on its way: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The owner writes to somebody else first (asks a colleague) and then stops.
// The person who asked has no answer, so today's route must get the question.
func TestReview3AWordToSomebodyElseIsNotTheAnswer(t *testing.T) {
	r := reviewRig(t)
	r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "dana"})
	ctx := review3Turn(t, WhoOwner, "turn:o", "q1")
	if err := comms.Door(ctx, comms.Exit{Way: comms.WayMessage, Target: "a colleague", Text: "do you know this one?"}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	r.tick(time.Minute)
	r.tick(time.Hour)
	if len(r.routed) != 1 && len(r.pages) == 0 {
		t.Errorf("dana waits for ever: routed %q, pages %q", r.routed, r.pages)
	}
}

// A loop answered the person; the agent's turn on the same event has
// something to tell the operator.
func TestReview3TheOperatorIsStillTold(t *testing.T) {
	reviewRig(t)
	send := func(turn, to, text string) error {
		return comms.Door(review3Turn(t, WhoRoute, turn, "q1"), comms.Exit{Way: comms.WayMessage, Target: to, Text: text}, func(context.Context) error { return nil })
	}
	if err := send("loop:gchat-watch", "dana", "we look into it"); err != nil {
		t.Fatal(err)
	}
	if err := send("turn:1", "the operator", "dana reports an outage"); err != nil {
		t.Errorf("the operator is not told: %v", err)
	}
}

// The machine's clock is set back three hours while an answer is on its way
// and the process dies: ten minutes later somebody must have dealt with it.
func TestReview3AClockSetBackDoesNotHoldAnAnswer(t *testing.T) {
	r := reviewRig(t)
	r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "dana"})
	func() {
		defer func() { _ = recover() }()
		_ = comms.Door(review3Turn(t, WhoOwner, "turn:o", "q1"), comms.Exit{Way: comms.WayMessage, Target: "dana", Text: "an answer"}, func(context.Context) error { panic("the process dies") })
	}()
	r.clock.Add(-3 * time.Hour)
	for range 15 {
		r.tick(time.Minute)
	}
	if row, _ := r.storedRow("q1"); row.Sending {
		t.Errorf("after 15 minutes still on its way: pages %q, routed %q", r.pages, r.routed)
	}
}

// The same for a question its owner never takes up.
func TestReview3AClockSetBackDoesNotKeepAQuestion(t *testing.T) {
	state := NotBegun
	r := uptakeRig(t, &state)
	r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "dana"})
	r.clock.Add(-3 * time.Hour)
	for range 15 {
		r.tick(time.Minute)
	}
	if len(r.routed) != 1 {
		t.Errorf("after 15 minutes nobody has it: routed %q", r.routed)
	}
}

// Every try fails, and so does the page (the same channel is down). When it
// is up again the operator must be told.
func TestReview3APageThatFailedIsMadeAgain(t *testing.T) {
	r := reviewRig(t)
	r.noPage = errors.New("the channel is down")
	for range failsBeforePage + 1 {
		_ = comms.Door(review3Turn(t, WhoRoute, "turn:1", "q1"), comms.Exit{Way: comms.WayMessage, Target: "dana", Text: "an answer"}, func(context.Context) error { return errors.New("provider down") })
	}
	r.noPage = nil
	r.tick(time.Minute)
	r.tick(time.Minute)
	if len(r.pages) != 1 {
		row, _ := r.storedRow("q1")
		t.Errorf("pages %q, routed %q, row %+v", r.pages, r.routed, row)
	}
}

// Holds: an owner that began, lives and never ends keeps a question only to
// its due time; one owner's answer is one; a second question in the same chat
// and a correction in the same turn go out.
func TestReview3WhatHolds(t *testing.T) {
	state := Working
	r := uptakeRig(t, &state)
	r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "dana"})
	for range 15 {
		r.tick(time.Minute)
	}
	if len(r.routed) != 1 {
		t.Errorf("an owner that never ends: routed %q", r.routed)
	}
	reviewRig(t)
	for _, s := range [][3]string{{"turn:1", "q8", "at five"}, {"turn:1", "q8", "sorry, at six"}, {"turn:2", "q9", "yes, room two"}} {
		if err := comms.Door(review3Turn(t, WhoRoute, s[0], s[1]), comms.Exit{Way: comms.WayMessage, Target: "dana", Text: s[2]}, func(context.Context) error { return nil }); err != nil {
			t.Errorf("%q: %v", s[2], err)
		}
	}
}

// The day excuses a question without an answer as "unknown and told". It
// looks only at the row: here every such question must have a page.
func TestReview3TheDayExcusesOnlyWhatWasTold(t *testing.T) {
	t.Cleanup(func() { comms.SetAnswerCheck(nil) })
	const n = 200
	d := newDay2(t, 1, day2Now, nil)
	for i := range n {
		d.arrive(i)
		d.until(d.now().Add(90 * time.Second))
	}
	d.until(d.now().Add(3 * time.Hour))
	excused := 0
	for k, e := range d.events {
		if !e.ask || len(d.sent[k]) > 0 {
			continue
		}
		excused++
		told := false
		for _, p := range d.r.pages {
			told = told || strings.Contains(p, k+" ")
		}
		if !told {
			row, _ := d.desks[0].storedRow(k)
			t.Errorf("%s has no answer, and the operator was not told: %+v", k, row)
		}
	}
	t.Logf("%d questions excused, %d pages", excused, len(d.r.pages))
}
