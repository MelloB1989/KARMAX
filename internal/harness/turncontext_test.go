package harness

import (
	"context"
	"testing"
	"time"
)

type askerKey struct{}

// Whoever reads memory from inside a session reads it as the one its turn
// answers: also when they stopped waiting, and nobody between turns.
func TestTheContextOfATurnIsItsCallers(t *testing.T) {
	runs := make(chan string, 4)
	sup := lateSupervisor(t, func(string, string, Turn) {})
	sup.cfg.SessionEnv = func(_, _, run string) []string { runs <- run; return nil }
	who := func(run string) any {
		if ctx := sup.TurnContext(run); ctx != nil {
			return ctx.Value(askerKey{})
		}
		return nil
	}
	if who("run-1") != nil {
		t.Error("a run that is not there answers somebody")
	}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), askerKey{}, "dana"))
	defer cancel()
	gaveUp := make(chan error, 1)
	go func() {
		_, err := sup.SendWith(ctx, "agent:nexus", "agent", "slower", Options{})
		gaveUp <- err
	}()
	first := <-runs
	for until := time.Now().Add(8 * time.Second); who(first) != "dana"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("a turn that runs has no context")
		}
	}
	cancel()
	time.Sleep(200 * time.Millisecond) // it has given up, and the session has not
	select {
	case <-gaveUp:
		t.Fatal("the turn ended too soon to show anything")
	default:
	}
	if got := who(first); got != "dana" {
		t.Errorf("a turn its caller gave up on answers %v", got)
	}
	if err := <-gaveUp; err == nil {
		t.Fatal("the caller did not give up")
	}
	// What the first run left behind is nobody's while the next one answers.
	seen, next := make(chan [2]any, 1), make(chan string, 1)
	go func() {
		second := <-runs
		next <- second
		for until := time.Now().Add(8 * time.Second); who(second) == nil && time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		}
		seen <- [2]any{who(first), who(second)}
	}()
	if _, err := sup.SendWith(context.WithValue(t.Context(), askerKey{}, "ravi"), "agent:nexus", "agent", "slow", Options{}); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != [2]any{nil, "ravi"} {
		t.Errorf("the first run and the second answer %v, want nobody and ravi", got)
	}
	// Between turns a session that is still there answers nobody.
	if _, err := sup.SendWith(context.WithValue(t.Context(), askerKey{}, "ravi"), "agent:nexus", "agent", "quick", Options{}); err != nil {
		t.Fatal(err)
	}
	if second := <-next; len(runs) != 0 || who(second) != nil {
		t.Errorf("between turns the session answers %v (%d new runs)", who(second), len(runs))
	}
}
