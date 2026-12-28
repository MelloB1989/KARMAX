package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// What a run leaves for later may say what it read in another chat, so the
// timer and the waiter say so too.
func TestWhatARunLeavesForLaterKnowsWhatItRead(t *testing.T) {
	gateOn(t)
	f := newSourceFlow(t, "handle", 0.5)
	f.rt.cfg = &config.KarmaxConfig{}
	f.rt.clock = clock.New(f.db, f.rt.bus, "", zap.NewNop())
	trigger := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
		"event_kind": string(bus.EventCommsMessage), "channel_type": "whatsapp", "audience": "group",
		"karmax_channel_id": "main", "channel_id": "team@g.us", "sender_id": "ana"}}
	for name, read := range map[string]bool{"read nothing": false, "read a direct chat": true} {
		// A workflow's kit is made anew for each of its calls.
		w := &wasmKit{rt: f.rt, loop: "watch"}
		w.setTrigger(trigger)
		w.shown.Store(new(memory.Turn))
		if read {
			memory.SawChat(w.base().ofTurn(context.Background()), "slack", "work", "D1")
		}
		if err := w.base().After("later", time.Hour, map[string]any{"text": "x"}); err != nil {
			t.Fatal(err)
		}
		timer, err := f.db.TimerByID(w.base().timerID("later"))
		if err != nil || timer == nil {
			t.Fatalf("%v, %v", timer, err)
		}
		var left memory.Source
		raw, _ := timer.Payload[memory.PayloadSource].(string)
		if err := json.Unmarshal([]byte(raw), &left); err != nil {
			t.Fatal(err)
		}
		var waits waitedRun
		if err := json.Unmarshal([]byte(w.base().whoWaits()), &waits); err != nil {
			t.Fatal(err)
		}
		if left.Apart != read || waits.Source.Apart != read {
			t.Errorf("%s: the timer has %+v, the waiter %+v", name, left, waits.Source)
		}
	}
}
