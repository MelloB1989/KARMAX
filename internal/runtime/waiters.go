package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Reviving runs that are waiting on the world.
//
// A run that called Await ended. What brings it back is this: every event is
// checked against the parked waiters, and the one that matches resolves its
// waiter and re-runs the loop on the SAME execution — so the steps it already
// finished return their recorded results and it carries on from the wait.

const waiterSweepEvery = time.Minute

// startWaiters wires the two ways a parked run comes back: a matching event,
// and a deadline passing.
func (rt *KarmaxRuntime) startWaiters(ctx context.Context) {
	// Every kind, because what a recipe waits on is decided when it runs, not
	// when the daemon starts.
	rt.bus.Consume(ctx, bus.SubWaiters, nil, func(_ context.Context, evt bus.Event) error {
		payload := evt.Payload
		if evt.Wrapped() && circle.Gated() {
			payload = bus.Unwrap(payload)
		}
		rt.resolveWaiters(ctx, evt.ID, string(evt.Kind), payload)
		return nil
	})

	go func() {
		t := time.NewTicker(waiterSweepEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rt.sweepWaiters(ctx)
			}
		}
	}()
}

// resolveWaiters wakes every parked run whose match this event satisfies.
func (rt *KarmaxRuntime) resolveWaiters(ctx context.Context, eventID, kind string, payload map[string]any) {
	pending, err := rt.store.PendingWaiters(kind)
	if err != nil {
		rt.log.Warn("could not read pending waiters", zap.String("kind", kind), zap.Error(err))
		return
	}
	for _, w := range pending {
		if !waiterMatches(w.MatchJSON, payload) {
			continue
		}
		body, err := json.Marshal(payload)
		if err != nil {
			continue
		}
		// Compare-and-set: two events arriving together must not resume the
		// same run twice.
		won, err := rt.store.ResolveWaiter(w.ID, eventID, string(body))
		if err != nil || !won {
			continue
		}
		queueStep("resolved")
		rt.log.Info("resuming a run that was waiting",
			zap.String("loop", w.Loop), zap.String("event", kind))
		rt.resumeWaiter(ctx, w, payload)
	}
}

// sweepWaiters gives up on waits whose deadline has passed. The run is resumed
// rather than abandoned, so the recipe gets to decide what a timeout means.
func (rt *KarmaxRuntime) sweepWaiters(ctx context.Context) {
	expired, err := rt.store.ExpireWaiters(time.Now())
	if err != nil {
		rt.log.Warn("could not expire waiters", zap.Error(err))
		return
	}
	for _, w := range expired {
		rt.log.Info("a wait timed out",
			zap.String("loop", w.Loop), zap.String("event", w.EventKind))
		rt.resumeWaiter(ctx, w, map[string]any{"timeout": true, "event": w.EventKind})
	}
}

// resumeWaiter re-runs the loop on its existing execution.
//
// Attempt 2 is what makes executionFor reuse the stored execution id, which is
// what makes the replay skip every step that already finished.
func (rt *KarmaxRuntime) resumeWaiter(ctx context.Context, w store.Waiter, payload map[string]any) {
	if circle.Gated() && w.Circle == "" {
		// From before the switch. It has its result and stays parked (parked.go).
		if _, err := rt.store.SetWaiterCircle(w.ID, "", store.WaiterHeld); err != nil {
			rt.log.Error("could not park a run that waited", zap.String("loop", w.Loop), zap.Error(err))
		}
		return
	}
	l, found := rt.loopkitLoops[w.Loop]
	if !found {
		rt.log.Warn("a waiter names a loop that is no longer installed",
			zap.String("loop", w.Loop))
		_ = rt.store.SetLoopTriggerStatus(store.LoopTriggerKey(w.Loop, store.ResumeEventID(w.ID)), store.LoopTriggerDone, false)
		return
	}
	trigger := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{}}
	for k, v := range payload {
		trigger.Payload[k] = v
	}
	trigger.Payload["event_id"] = store.ResumeEventID(w.ID) // its row, made as the waiter resolved
	trigger.Payload["event_kind"] = w.EventKind
	trigger.Payload["resumed"] = true
	if circle.Gated() {
		trigger.Payload[bus.PayloadRun] = w.Circle
	}
	go rt.runLoopOn(ctx, l, trigger, 2, w.ExecutionID)
}

// waiterMatches reports whether every field the recipe asked for is present in
// the event with that value. An empty match is deliberately permissive — the
// recipe said "any event of this kind".
func waiterMatches(matchJSON string, payload map[string]any) bool {
	if strings.TrimSpace(matchJSON) == "" || matchJSON == "{}" || matchJSON == "null" {
		return true
	}
	var want map[string]string
	if err := json.Unmarshal([]byte(matchJSON), &want); err != nil {
		return false
	}
	for k, v := range want {
		got, ok := payload[k]
		if !ok || !strings.EqualFold(fmt.Sprint(got), v) {
			return false
		}
	}
	return true
}
