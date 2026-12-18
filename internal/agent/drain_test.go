package agent

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// A shutdown waits for a running turn to finish before stopping the agent.
func TestDrainWaitsForTheRunningTurn(t *testing.T) {
	a := replyTestAgent(t)
	a.inflight.Add(1)
	go func() { time.Sleep(200 * time.Millisecond); a.inflight.Add(-1) }()
	start := time.Now()
	if busy := a.Drain(time.Now().Add(3 * time.Second)); busy != 0 {
		t.Fatalf("still busy: %d", busy)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Error("Drain returned before the turn finished")
	}
}

// A drain gives up at its deadline and says how many turns are still running.
func TestDrainGivesUpAtItsDeadline(t *testing.T) {
	a := replyTestAgent(t)
	a.inflight.Add(1)
	if busy := a.Drain(time.Now().Add(100 * time.Millisecond)); busy != 1 {
		t.Errorf("busy = %d, want 1", busy)
	}
}

// While draining, a delivered event starts no turn and its journal row stays
// open, so the next start redelivers it instead of it being lost.
func TestADrainingAgentLeavesNewTurnsForTheNextStart(t *testing.T) {
	a := replyTestAgent(t)
	evt := bus.NewEvent(bus.EventCommsMessage, "test", map[string]any{"content": "hi"})
	if _, err := a.store.StartAgentTurn(store.AgentTurn{ID: evt.ID, AgentID: "nexus", EventID: evt.ID,
		EventKind: string(evt.Kind), EventJSON: "{}", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	a.Drain(time.Now())
	a.handleOne(evt)
	turns, err := a.store.ReapStaleTurns(time.Now().Add(time.Second), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].EventID != evt.ID || turns[0].Status != store.TurnInterrupted {
		t.Errorf("reaped %+v, want the turn left open for redelivery", turns)
	}
}

// A turn cut off by the agent stopping is an interruption, not a failure.
func TestAStoppingAgentIsShuttingDown(t *testing.T) {
	a := replyTestAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	a.ctx = ctx
	if a.shuttingDown() {
		t.Fatal("a running agent is not shutting down")
	}
	cancel()
	if !a.shuttingDown() {
		t.Error("an agent whose context ended is shutting down")
	}
	b := replyTestAgent(t)
	b.status = StatusStopping
	if !b.shuttingDown() {
		t.Error("a stopping agent is shutting down")
	}
}
