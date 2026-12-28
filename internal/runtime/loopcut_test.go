package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Whoever is about to restart the daemon asks how many loop runs that cuts off.
// A run that ignores its limit stops counting, or one hung loop would hold every
// restart.
func TestLoopsRunningCountsRunsUntilTheirLimit(t *testing.T) {
	shortRuns(t, 400*time.Millisecond, time.Second)
	rt := loopRuntime(t)
	release := make(chan struct{})
	hangs := loopkit.Loop{Name: "hangs", Run: func(context.Context, loopkit.Kit) error {
		<-release // takes no notice of its context
		return nil
	}}
	if n := rt.LoopsRunning(); n != 0 {
		t.Fatalf("with nothing running: %d", n)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		rt.runLoopDurable(context.Background(), hangs, loopkit.Trigger{Kind: loopkit.TriggerSchedule}, 1)
	}()
	waitUntil(t, "the run to count", func() bool { return rt.LoopsRunning() == 1 })
	waitUntil(t, "the hung run to stop counting", func() bool { return rt.LoopsRunning() == 0 })
	if _, still := rt.loopsInFlight.Load("hangs"); !still {
		t.Error("the hung run no longer holds its loop: a second copy could start")
	}
	close(release)
	<-done
}

// A recipe's run counts too, and stops counting as it ends.
func TestLoopsRunningCountsARecipe(t *testing.T) {
	rt := loopRuntime(t)
	seen := make(chan int, 1)
	rt.runLoopDurable(context.Background(), loopkit.Loop{Name: "recipe:tidy",
		Run: func(context.Context, loopkit.Kit) error { seen <- rt.LoopsRunning(); return nil }},
		loopkit.Trigger{Kind: loopkit.TriggerSchedule}, 1)
	if n := <-seen; n != 1 {
		t.Errorf("during the run: %d, want 1", n)
	}
	if n := rt.LoopsRunning(); n != 0 {
		t.Errorf("after the run: %d, want 0", n)
	}
}

// A run the daemon's stop cut off says so. It is still retried, and one that had
// already sent something still is not.
func TestARunCutOffByAStopSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		stop    bool
		fails   error
		says    string
		retried bool
	}{
		"stopped":              {true, nil, "the daemon stopped", true},
		"stopped after a send": {true, &partialWorkFailure{err: context.Canceled, sends: 1}, "the daemon stopped", false},
		"failed by itself":     {false, errors.New("no such chat"), "no such chat", true},
	} {
		t.Run(name, func(t *testing.T) {
			rt := loopRuntime(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			rt.runLoopDurable(ctx, loopkit.Loop{Name: "watch", Run: func(ctx context.Context, _ loopkit.Kit) error {
				if !c.stop {
					return c.fails
				}
				stop()
				<-ctx.Done()
				if c.fails != nil {
					return c.fails
				}
				return fmt.Errorf("claude: %w", ctx.Err())
			}}, loopkit.Trigger{Kind: loopkit.TriggerSchedule}, 1)

			states, err := rt.store.LoopStates()
			if err != nil || len(states) != 1 {
				t.Fatalf("states %v, %v", states, err)
			}
			st := states[0]
			if !strings.Contains(st.LastError, c.says) || strings.Contains(st.LastError, "limit") {
				t.Errorf("the record says %q, want %q in it", st.LastError, c.says)
			}
			if !c.stop && strings.Contains(st.LastError, "cut off") {
				t.Errorf("a failure of its own reads as a stop: %q", st.LastError)
			}
			if got := st.NextRetryAt != nil; got != c.retried {
				t.Errorf("retried: %v, want %v", got, c.retried)
			}
		})
	}
}
