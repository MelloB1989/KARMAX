package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// loopRuntime is just enough of a runtime to run loops durably.
func loopRuntime(t *testing.T) *KarmaxRuntime {
	t.Helper()
	// The loops installed on the machine running the tests are not the
	// test's: a runtime here sees empty loop, recipe and data directories of its own.
	for _, dir := range []string{"KARMAX_LOOPS_DIR", "KARMAX_RECIPES_DIR", "KARMAX_DATA_DIR"} {
		t.Setenv(dir, t.TempDir())
	}
	db := testStore(t)
	return &KarmaxRuntime{
		store: db, log: zap.NewNop(), cfg: &config.KarmaxConfig{},
		memory:           memory.NewFactory(t.TempDir(), db, zap.NewNop()),
		pending:          newPendingTriggers(),
		loopDefaultAgent: "agent-1",
	}
}

// shortRuns makes a run's deadline and lease milliseconds long for one test.
func shortRuns(t *testing.T, timeout, lease time.Duration) {
	t.Helper()
	wasTimeout, wasLease := loopRunTimeout, leaseTTL
	loopRunTimeout, leaseTTL = timeout, lease
	t.Cleanup(func() { loopRunTimeout, leaseTTL = wasTimeout, wasLease })
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A run that outlives its deadline still holds its loop: memory-merge ran
// nineteen minutes on a fourteen-minute limit, past its fifteen-minute lease,
// and any trigger after minute fifteen would have started a second copy
// beside it. However a loop overruns, a second copy never starts while the
// first is in flight — and once it returns, the loop runs again.
func TestARunPastItsDeadlineKeepsItsLease(t *testing.T) {
	shortRuns(t, 30*time.Millisecond, 90*time.Millisecond)
	rt := loopRuntime(t)

	var inFlight, most, runs atomic.Int32
	release := make(chan struct{})
	l := loopkit.Loop{Name: "slow-pass", Run: func(ctx context.Context, k loopkit.Kit) error {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		runs.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		// Stuck in a call that does not take the run's context.
		<-release
		return nil
	}}
	run := func() chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			rt.runLoopDurable(context.Background(), l, loopkit.Trigger{Kind: loopkit.TriggerSchedule}, 1)
		}()
		return done
	}

	first := run()
	waitUntil(t, "the first run to start", func() bool { return runs.Load() == 1 })
	// Well past the deadline and three leases long.
	time.Sleep(4 * leaseTTL)

	second := run()
	select {
	case <-second:
	case <-time.After(300 * time.Millisecond):
	}
	if got := runs.Load(); got != 1 {
		t.Errorf("a second copy started while the first was still in flight (%d runs)", got)
	}

	close(release)
	for _, done := range []chan struct{}{first, second} {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("a run did not return")
		}
	}
	if m := most.Load(); m != 1 {
		t.Errorf("%d copies of the loop ran at once", m)
	}

	before := runs.Load()
	<-run()
	if runs.Load() != before+1 {
		t.Error("the loop did not run again once the overrunning run returned")
	}
}

// runHeld starts a run of a loop that stays in flight until release is
// closed, and returns when it has begun, with the context it was given.
func runHeld(t *testing.T, rt *KarmaxRuntime, name string, release chan struct{}, runs, most *atomic.Int32) (context.Context, chan struct{}) {
	t.Helper()
	var inFlight atomic.Int32
	ctxs := make(chan context.Context, 8)
	l := loopkit.Loop{Name: name, Run: func(ctx context.Context, k loopkit.Kit) error {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		runs.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		ctxs <- ctx
		<-release
		return nil
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		rt.runLoopDurable(context.Background(), l, loopkit.Trigger{Kind: loopkit.TriggerSchedule}, 1)
	}()
	select {
	case ctx := <-ctxs:
		return ctx, done
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not start")
		return nil, nil
	}
}

// expireLease makes a loop's lease look run out, as a renewal that came too
// late leaves it: the machine slept, the disk or database stalled past the
// lease, or the clock was set forward.
func expireLease(t *testing.T, rt *KarmaxRuntime, loop string) {
	t.Helper()
	if _, err := rt.store.DB().Exec(`UPDATE loop_state SET lease_until = ? WHERE loop = ?`,
		time.Now().Add(-time.Minute).UTC(), loop); err != nil {
		t.Fatal(err)
	}
}

// A renewal that comes late lets the lease run out under a run still in
// flight. Nothing else in this process may start the loop while that run can
// still act, lease or no lease.
func TestALateRenewalDoesNotStartASecondCopy(t *testing.T) {
	shortRuns(t, 30*time.Millisecond, time.Hour) // no renewal comes in the test's time
	rt := loopRuntime(t)
	var runs, most atomic.Int32
	release := make(chan struct{})
	l := loopkit.Loop{Name: "late-renewal"}
	_, first := runHeld(t, rt, l.Name, release, &runs, &most)

	expireLease(t, rt, l.Name)
	second := make(chan struct{})
	go func() {
		defer close(second)
		rt.runLoopDurable(context.Background(), loopkit.Loop{Name: l.Name, Run: func(ctx context.Context, k loopkit.Kit) error {
			runs.Add(1)
			return nil
		}}, loopkit.Trigger{Kind: loopkit.TriggerSchedule}, 1)
	}()
	<-second
	if got := runs.Load(); got != 1 {
		t.Errorf("a second copy started beside a run whose lease ran out (%d runs)", got)
	}
	close(release)
	<-first
}

// A run whose lease another process has taken is told so: its context ends,
// so that it stops acting.
func TestARunThatLostItsLeaseIsStopped(t *testing.T) {
	shortRuns(t, time.Hour, 90*time.Millisecond)
	rt := loopRuntime(t)
	var runs, most atomic.Int32
	release := make(chan struct{})
	ctx, first := runHeld(t, rt, "lost-lease", release, &runs, &most)

	expireLease(t, rt, "lost-lease")
	if got, err := rt.store.AcquireLoopLease("lost-lease", "another process", time.Hour); err != nil || !got {
		t.Fatalf("could not take the lease as another process would: %v %v", got, err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Error("a run that lost its lease to another process was not stopped")
	}
	close(release)
	<-first
}

// The other process that took the loop answers the trigger; the run that lost
// its lease is stopped, and must not open that trigger again.
func TestR10AStoppedRunDoesNotReopenAnAnsweredTrigger(t *testing.T) {
	shortRuns(t, time.Hour, 90*time.Millisecond)
	rt := loopRuntime(t)
	tr := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_id": "e1", "chat_id": "c1"}}
	if err := rt.ownLoopTrigger("lost", tr); err != nil {
		t.Fatal(err)
	}
	in := make(chan struct{})
	l := loopkit.Loop{Name: "lost", Run: func(ctx context.Context, k loopkit.Kit) error {
		close(in)
		<-ctx.Done()
		return ctx.Err()
	}}
	done := make(chan struct{})
	go func() { defer close(done); rt.runLoopDurable(context.Background(), l, tr, 1) }()
	<-in
	key := triggerKey("lost", tr)
	if err := rt.store.SetLoopTriggerStatus(key, store.LoopTriggerDone, true); err != nil {
		t.Fatal(err)
	}
	expireLease(t, rt, "lost")
	if ok, err := rt.store.AcquireLoopLease("lost", "another process", time.Hour); err != nil || !ok {
		t.Fatal(ok, err)
	}
	<-done
	row, _, err := rt.store.GetLoopTrigger(key)
	if err != nil || row.Status != store.LoopTriggerDone {
		t.Fatalf("the answered trigger is %q again (%v), so it runs once more", row.Status, err)
	}
	// Nor may the loop be retried without the message.
	states, err := rt.store.LoopStates()
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range states {
		if st.Loop == "lost" && st.NextRetryAt != nil {
			t.Errorf("a bare retry is scheduled for %v after its trigger was answered", st.NextRetryAt)
		}
	}
}
