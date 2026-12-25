package runtime

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Review: a row the second round left with acted = 2, a question put and not
// known to have ended, read by this older binary: it counts as acted, so the
// message is not run again, and the row closes.
func TestReviewGoingBackReadsAnAskedTriggerAsActed(t *testing.T) {
	for _, status := range []string{store.LoopTriggerRunning, store.LoopTriggerRetry, store.LoopTriggerQueued} {
		t.Run(status, func(t *testing.T) {
			before := loopRuntime(t)
			if err := before.ownLoopTrigger("chat-monitor", groupMessage("ev")); err != nil {
				t.Fatal(err)
			}
			if _, err := before.store.DB().Exec(`UPDATE loop_triggers SET acted = 2, status = ?, attempts = 1`, status); err != nil {
				t.Fatal(err)
			}
			if !triggerStatus(t, before, "chat-monitor", "ev").Acted {
				t.Error("not read as acted")
			}
			rec := &recordingLoop{}
			rt := restartWith(t, before, rec.loop("chat-monitor"))
			rt.replayLoopTriggers(t.Context())
			time.Sleep(300 * time.Millisecond)
			notes, err := rt.store.ListNotifications(20)
			if err != nil {
				t.Fatal(err)
			}
			row := triggerStatus(t, rt, "chat-monitor", "ev")
			if len(rec.got()) != 0 || row.Status != store.LoopTriggerDone || len(notes) != 1 {
				t.Errorf("ran %d times, row %+v, %d notices", len(rec.got()), row, len(notes))
			}
		})
	}
}
