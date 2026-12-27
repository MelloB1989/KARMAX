package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A session that has never run a task asks the orchestrator, is given an
// inbox for the answer, and gets the first thing the orchestrator tells it.
func TestASessionAsksTheOrchestratorAndIsAnswered(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.orchestratorAskPoll = 2 * time.Millisecond
	ctx := context.Background()

	// Before it asks, nobody can write to it: it is not a name fleetd knows.
	if err := f.Tell(ctx, "karmax", "cc-12ab34cd", "hello", t0); err == nil {
		t.Fatal("a session that never asked already had an inbox")
	}
	type out struct {
		ans OrchestratorAnswer
		err error
	}
	done := make(chan out, 1)
	go func() {
		a, err := f.AskOrchestrator(ctx, "cc-12ab34cd", "who owns the billing migration?", time.Minute, t0)
		done <- out{a, err}
	}()
	eventually(t, "the question reaches the orchestrator", func() bool {
		return strings.Contains(strings.Join(boxes["karmax"].snapshotCalls(), "\n"), "relay cc-12ab34cd→karmax: From: session cc-12ab34cd\nwho owns the billing migration?")
	})
	select {
	case o := <-done:
		t.Fatalf("answered before the orchestrator spoke: %+v %v", o.ans, o.err)
	default:
	}
	if err := f.Tell(ctx, "karmax", "cc-12ab34cd", "Priya does; decided in March.", t0.Add(time.Second)); err != nil {
		t.Fatalf("the orchestrator could not answer the session: %v", err)
	}
	select {
	case o := <-done:
		if o.err != nil || !o.ans.Answered || o.ans.Text != "Priya does; decided in March." || o.ans.From != "karmax" {
			t.Fatalf("answer %+v, %v", o.ans, o.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the answer never reached the asker")
	}
	// What it was told before this question is not this question's answer.
	go func() {
		a, err := f.AskOrchestrator(ctx, "cc-12ab34cd", "and who reviews it?", 40*time.Millisecond, t0.Add(time.Minute))
		done <- out{a, err}
	}()
	select {
	case o := <-done:
		if o.err != nil || o.ans.Answered || !strings.Contains(o.ans.Note, "fleetctl inbox --as cc-12ab34cd") {
			t.Fatalf("an old message answered a new question, or the wait did not say where the answer goes: %+v %v", o.ans, o.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait outlived its timeout")
	}
}

// The operator asks under their own name; an agent and the orchestrator do
// not ask this way, and a question says who asks and what.
func TestWhoMayAskTheOrchestrator(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.orchestratorAskPoll = 2 * time.Millisecond
	ctx := context.Background()
	for _, c := range []struct{ from, text string }{{"agent-03", "hello"}, {"karmax", "hello"}, {"", "hello"}, {"cc-1", "  "}} {
		if _, err := f.AskOrchestrator(ctx, c.from, c.text, time.Second, t0); !errors.Is(err, ErrBadInput) {
			t.Errorf("ask from %q %q: %v, want bad input", c.from, c.text, err)
		}
	}
	done := make(chan OrchestratorAnswer, 1)
	go func() {
		a, _ := f.AskOrchestrator(ctx, ledger.Operator, "what is on today?", time.Minute, t0)
		done <- a
	}()
	time.Sleep(20 * time.Millisecond) // the question is filed before the answer is
	if err := f.Tell(ctx, "karmax", ledger.Operator, "Two meetings.", t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-done:
		if !a.Answered || a.Text != "Two meetings." {
			t.Fatalf("answer %+v", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the operator was not answered")
	}
}
