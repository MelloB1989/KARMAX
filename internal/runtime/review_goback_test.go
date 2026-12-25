package runtime

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// The rows are those loop-resume leaves at a stop; the code is the release's.
func TestReviewGoingBack(t *testing.T) {
	for _, tc := range []struct{ name, event, status, loopState string }{
		{"woken run", "resume:w1", "pending", ""},
		{"failed message", "m", "retry", ""},
		{"interrupted message", "m", "running", ""},
		// What the release itself leaves: the loop names the execution too.
		{"failed message, loop_state set", "m", "retry", "E"},
		{"interrupted message, loop_state set", "m", "running", "E"},
		{"woken run, loop_state set", "resume:w1", "pending", "E"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := loopRuntime(t)
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := rt.store.DB().Exec(q, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`ALTER TABLE loop_triggers ADD COLUMN execution TEXT NOT NULL DEFAULT ''`)
			var mu sync.Mutex
			sent, ran := 0, 0
			l := loopkit.Loop{Name: "chat", Run: func(ctx context.Context, k loopkit.Kit) error {
				if _, err := k.Step("send", func() (string, error) {
					mu.Lock()
					defer mu.Unlock()
					sent++
					return "", nil
				}); err != nil {
					return err
				}
				if tc.event == "resume:w1" {
					if _, err := k.(*loopKit).Await(ctx, "wait", loopkit.AwaitSpec{Event: "answered"}); err != nil {
						return err
					}
				}
				mu.Lock()
				defer mu.Unlock()
				ran++
				return nil
			}}
			rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
			if err := rt.store.SaveLoopStep("E", l.Name, "send", ""); err != nil {
				t.Fatal(err)
			}
			if err := rt.store.ArmWaiter(store.Waiter{ID: "w1", ExecutionID: "E", Loop: l.Name, Step: "wait", EventKind: "answered"}); err != nil {
				t.Fatal(err)
			}
			if _, err := rt.store.ResolveWaiter("w1", `{"text":"yes"}`); err != nil {
				t.Fatal(err)
			}
			if _, err := rt.store.RecordLoopTrigger(store.LoopTrigger{Loop: l.Name, EventID: tc.event, Kind: "event", Conversation: "event:" + tc.event, Payload: `{}`}); err != nil {
				t.Fatal(err)
			}
			exec(`UPDATE loop_triggers SET status = ?, attempts = 1, execution = 'E'`, tc.status)

			if err := rt.store.SetLoopExecution(l.Name, tc.loopState); err != nil {
				t.Fatal(err)
			}

			rt.replayLoopTriggers(context.Background())
			waitUntil(t, "the row to close", func() bool {
				open, err := rt.store.OpenLoopTriggers(l.Name)
				return err == nil && len(open) == 0
			})
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if sent != 0 || ran != 1 {
				t.Errorf("going back: the finished step ran again %d time(s), the run finished %d time(s)", sent, ran)
			}
		})
	}
}
