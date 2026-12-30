package runtime

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Durable loop execution.
//
// Four properties, each of which was missing and each of which cost something
// real:
//
//   - A failed run is RETRIED with backoff and dead-lettered if it keeps
//     failing, instead of logged and forgotten. 141 failures over three days
//     were dropped this way.
//   - Only one run of a loop is in flight at a time, enforced by a lease in
//     SQLite rather than by hoping the schedule is slower than the work.
//   - A panic in loop code fails that run instead of taking the daemon down.
//   - Every run is recorded, so a loop that has gone quiet is visible rather
//     than merely absent.

const (
	// maxAttempts before a run is dead-lettered. Three is enough to ride out a
	// restart or a brief outage; more just delays the moment someone is told.
	maxAttempts = 3
	// retryBase is the first backoff; it doubles per attempt (1m, 2m, 4m).
	retryBase = time.Minute
)

// Variables only so a test can run them in milliseconds.
var (
	// leaseTTL must exceed the run timeout, or a slow run loses its lease and a
	// second copy starts alongside it — the exact overlap this prevents. The
	// run stays under fifteen minutes too, the claim a LYZN task is lent for.
	loopRunTimeout = 14 * time.Minute
	leaseTTL       = 15 * time.Minute
)

// stepHook lets a test stop at a named step of a run: finding its loop busy,
// having a waiting run in hand, queueing its event, noting so, and each write as
// it ends.
var stepHook atomic.Pointer[func(step string)]

func queueStep(step string) {
	if f := stepHook.Load(); f != nil {
		(*f)(step)
	}
}

// retryDelay is how long to wait before attempt n+1.
func retryDelay(attempt int) time.Duration {
	d := retryBase << (attempt - 1)
	if d > 30*time.Minute {
		d = 30 * time.Minute
	}
	return d
}

// lyznSessionStaleCutoff is how far back the six-hour sweep looks before it
// gives up on a coding_sessions row nobody reclaimed — a week, matching
// harness.prune's own default cutoff in spirit.
//
// Kept as its own function, rather than inlined at the retryWorker call
// site, so a test can invoke exactly the computation production uses. A
// reviewer once replaced the call site's cutoff with time.Now() — widening
// it to reap live sessions on the next tick — and the whole suite stayed
// green, because nothing exercised this specific computation in isolation.
func lyznSessionStaleCutoff(now time.Time) time.Time {
	return now.AddDate(0, 0, -7)
}

// runLoopDurable executes a loop with a lease, a run record, and a retry.
//
// Replaces the previous fire-and-forget goroutine. The signature keeps the
// trigger because a retry has to remember what originally caused the work.
func (rt *KarmaxRuntime) runLoopDurable(parent context.Context, l loopkit.Loop, trigger loopkit.Trigger, attempt int) {
	rt.runLoopOn(parent, l, trigger, attempt, "")
}

// runLoopOn is runLoopDurable with the execution pinned.
//
// A resumed run MUST carry the execution its waiter was armed under. Deriving
// it from loop_state instead would be wrong the moment one loop has two cases
// in flight: that column holds a single id per loop, so the ticket that woke up
// would replay the other ticket's checkpoints.
func (rt *KarmaxRuntime) runLoopOn(parent context.Context, l loopkit.Loop, trigger loopkit.Trigger, attempt int, execution string) {
	r := queuedRun{Trigger: trigger, attempt: attempt, execution: execution}
	if trigger.Kind != loopkit.TriggerEvent && triggerKey(l.Name, trigger) == "" {
		// A schedule may safely skip a tick: the next does the same work.
		run, began := rt.beginRun(l, r)
		if began != runBegan {
			rt.log.Info("loop already running; skipping this trigger",
				zap.String("loop", l.Name), zap.String("trigger", trigger.Kind))
			return
		}
		rt.finishRun(parent, l, r, run)
		return
	}
	// An event may not. The trigger carries a message that exists nowhere else
	// — the bus offset has already moved past it — so it takes its place among
	// those waiting for the loop, and the oldest of them runs. See loopqueue.go.
	r = rt.waitingRun(l.Name, trigger, attempt, execution)
	if !rt.pending.add(l.Name, r) {
		rt.log.Warn("too much waits for this loop; an event is left for the next start",
			zap.String("loop", l.Name), zap.String("trigger", trigger.Kind))
		return
	}
	if rt.startOldest(parent, l) {
		return
	}
	queueStep("busy")
	rt.log.Info("loop is busy; queued this event for when it finishes",
		zap.String("loop", l.Name),
		zap.String("conversation", conversationOf(trigger)),
		zap.Int("waiting", rt.pending.waiting(l.Name)))
	// The queue is memory; the trigger's row is what outlives a crash.
	queueStep("queued")
	rt.noteQueued(l.Name, trigger, attempt)
	// Whoever held the loop may be no run of this process, and then does not
	// come for the queue as it ends.
	rt.startOldest(parent, l)
}

// loopRun is a run that has its loop.
type loopRun struct {
	id, execution string
	leased        bool
	started       time.Time
}

type began int

const (
	runBegan began = iota
	loopBusy       // another run has the loop
	runOver        // its trigger was handled meanwhile
)

// beginRun takes the loop for a run and claims its trigger.
//
// Single-flight. A loop that is already running is not run again: the old
// behaviour let a 4-minute run on a 2-minute schedule pile up, which is how
// the same WhatsApp message got answered twice.
func (rt *KarmaxRuntime) beginRun(l loopkit.Loop, r queuedRun) (loopRun, began) {
	// The lease alone is not enough: a renewal that comes late (the machine
	// slept, the database stalled, the clock was set forward) lets it run out
	// while the run is still in flight, and the next trigger would take it and
	// start a second copy beside the first. This process knows its own runs,
	// so it never starts one while another of the same loop can still act.
	if _, busy := rt.loopsInFlight.LoadOrStore(l.Name, time.Now()); busy {
		return loopRun{}, loopBusy
	}
	run, b := rt.takeLoop(l, r)
	if b != runBegan {
		rt.loopsInFlight.Delete(l.Name)
	}
	return run, b
}

// LoopsRunning is how many loop runs a stop of the daemon would cut off now:
// workflows, compiled-in loops and recipes alike. A run past loopRunTimeout is
// left out: it was told to end and did not, so nobody should wait for it.
func (rt *KarmaxRuntime) LoopsRunning() int {
	n := 0
	rt.loopsInFlight.Range(func(_, began any) bool {
		if time.Since(began.(time.Time)) <= loopRunTimeout {
			n++
		}
		return true
	})
	return n
}

// takeLoop is beginRun once no other run of this process has the loop.
func (rt *KarmaxRuntime) takeLoop(l loopkit.Loop, r queuedRun) (loopRun, began) {
	run := loopRun{id: uuid.New().String(), started: time.Now()}
	row := store.LoopRun{ID: run.id, Loop: l.Name, Trigger: r.Kind, Attempt: r.attempt, StartedAt: run.started}
	got, err := rt.store.BeginLoopRun(row, leaseTTL, triggerKey(l.Name, r.Trigger), r.execution)
	switch {
	case err == nil && got.Over:
		return run, runOver
	case err == nil && !got.Leased:
		return run, loopBusy
	case err == nil:
		run.leased, run.execution = true, got.Execution
		return run, runBegan
	}
	rt.log.Warn("loop lease failed; running anyway", zap.String("loop", l.Name), zap.Error(err))
	var begun bool
	if run.execution, begun = rt.beginTrigger(l.Name, r.Trigger, r.attempt, r.execution); !begun {
		return run, runOver
	}
	if err := rt.store.StartLoopRun(row); err != nil {
		rt.log.Warn("could not record loop run", zap.String("loop", l.Name), zap.Error(err))
	}
	return run, runBegan
}

// finishRun runs a loop that beginRun began, and records how it ended.
//
// The order at the end is what a stop in between leaves: the trigger closes
// and the run is recorded first, and the finished steps go last, for whatever
// is still open then runs again and must find them.
func (rt *KarmaxRuntime) finishRun(parent context.Context, l loopkit.Loop, r queuedRun, run loopRun) {
	trigger, attempt, runID, executionID, started := r.Trigger, r.attempt, run.id, run.execution, run.started
	// The lease lasts as long as the run, not a fixed term. See holdLease.
	stopHolding := func() {}
	// A run that another process has taken the loop from stops acting.
	runCtx, lost := context.WithCancel(parent)
	defer lost()
	if run.leased {
		stopHolding = rt.holdLease(l.Name, runID, time.Now(), lost)
	}
	defer func() {
		stopHolding()
		rt.loopsInFlight.Delete(l.Name)
		if err := rt.store.ReleaseLoopLease(l.Name, runID); err != nil {
			rt.log.Warn("could not release loop lease", zap.String("loop", l.Name), zap.Error(err))
		}
		queueStep("released")
		// After the lease is gone, so a queued event can take it.
		rt.drainPending(parent, l)
	}()
	queueStep("begun")

	// One write to the loop's log for the whole run, made however it ends.
	runLog := rt.beginRunLog(l.Name)
	sends := rt.newRunSends(l.Name, runID, executionID)
	runErr := rt.executeLoop(runCtx, l, trigger, executionID, sends)
	if runErr != nil && !loopkit.Suspended(runErr) && runCtx.Err() != nil {
		// Not the loop's own failure, and the record must not read as one.
		why := "another process took the loop"
		if parent.Err() != nil {
			why = "the daemon stopped"
		}
		runErr = fmt.Errorf("cut off, %s: %w", why, runErr)
	}
	rt.endRunLog(runLog, runErr != nil)
	queueStep("ran")

	if runErr == nil {
		rt.finishTrigger(l.Name, trigger)
		queueStep("closed")
		sends.finished()
		queueStep("finished")
		if err := rt.store.FinishLoopRun(runID, l.Name, "ok", "", attempt, nil); err != nil {
			rt.log.Warn("could not record loop success", zap.String("loop", l.Name), zap.Error(err))
		}
		queueStep("recorded")
		rt.finishExecution(l.Name, executionID)
		queueStep("cleared")
		rt.log.Info("loopkit loop done",
			zap.String("loop", l.Name), zap.Duration("took", time.Since(started)))
		return
	}

	// Suspended is not failed. The run parked on an event, so its checkpoints
	// are KEPT — finishExecution would delete exactly the record that lets the
	// resumed run skip the work it already did — and no retry is scheduled,
	// because nothing is wrong and the thing it waits for has not happened yet.
	if loopkit.Suspended(runErr) {
		// Its waiter, not a replay, resumes it.
		rt.finishTrigger(l.Name, trigger)
		if err := rt.store.ParkLoopExecution(l.Name, executionID); err != nil {
			rt.log.Warn("could not park the loop execution", zap.String("loop", l.Name), zap.Error(err))
		}
		queueStep("parked")
		if err := rt.store.FinishLoopRun(runID, l.Name, "waiting", runErr.Error(), attempt, nil); err != nil {
			rt.log.Warn("could not record a suspended run", zap.String("loop", l.Name), zap.Error(err))
		}
		rt.log.Info("loop parked, waiting on an event",
			zap.String("loop", l.Name), zap.String("why", runErr.Error()))
		return
	}

	// Failure. Schedule a retry unless this loop has had its chances — or
	// unless retrying would repeat something a human already received.
	status, msg := "failed", runErr.Error()
	var next *time.Time
	var partial *partialWorkFailure
	sent := sends.entries()
	if errors.As(runErr, &partial) && len(sent) == 0 {
		sent = []runEntry{{Kind: fmt.Sprintf("%d message(s)", partial.sends), State: sendWent}}
	}
	if rt.wouldRepeat(executionID, sent) {
		// The run failed AFTER it had already messaged, called or posted. A
		// retry re-runs the whole decision and re-sends with fresh wording —
		// which is how one "call Quinn until he responds" became three calls
		// and three differently-worded progress reports across the retry
		// ladder. The failure is reported instead of retried: the operator can
		// redo what was genuinely lost, which is recoverable, where a triple
		// send to a third party is not.
		rt.finishTrigger(l.Name, trigger)
		how := "failed"
		if runCtx.Err() != nil {
			how = "was cut off"
		}
		rt.closeSentRun(store.LoopRun{ID: runID, Loop: l.Name, Attempt: attempt},
			runNotes{Execution: executionID, Entries: sent}, how, "failed", msg)
		return
	}
	if row, ok := rt.actedTrigger(l.Name, trigger); ok {
		// A session of another circle acted for the run: the same rule.
		// Told before it is done: a trigger that is done is not looked at again
		// after a crash, and the telling is once for a trigger.
		rt.tellLoopActed(l.Name, row.Key, row.Conversation, row.Asked)
		rt.finishTrigger(l.Name, trigger)
		rt.log.Error("loop failed after it may have acted; NOT retried", zap.String("loop", l.Name), zap.Error(runErr))
		if err := rt.store.FinishLoopRun(runID, l.Name, "failed", msg, attempt, nil); err != nil {
			rt.log.Warn("could not record loop failure", zap.String("loop", l.Name), zap.Error(err))
		}
		rt.finishExecution(l.Name, executionID)
		return
	}
	if wait, ok := rt.harnessWait(runErr); ok {
		// Quota is not the loop's fault: wait for the window without spending an attempt; the floor of 1 keeps checkpoints.
		// The message waits for the window with the loop, payload and all.
		if rt.retryTrigger(l.Name, trigger) {
			t := time.Now().Add(wait)
			next = &t
			rt.log.Warn("loop deferred until the harness is available",
				zap.String("loop", l.Name), zap.Int("attempt", attempt), zap.Time("retry_at", t), zap.Error(runErr))
		} else {
			rt.log.Warn("loop failed; its trigger is already done, so NOT retried",
				zap.String("loop", l.Name), zap.Int("attempt", attempt), zap.Error(runErr))
		}
		if err := rt.store.FinishLoopRun(runID, l.Name, "failed", msg, max(attempt-1, 1), next); err != nil {
			rt.log.Warn("could not record loop failure", zap.String("loop", l.Name), zap.Error(err))
		}
		return
	}
	if attempt >= maxAttempts {
		status = "dead"
		rt.log.Error("loop failed permanently; work was NOT done",
			zap.String("loop", l.Name), zap.Int("attempts", attempt), zap.Error(runErr))
		// A dead loop is the one thing here worth interrupting someone about:
		// it means scheduled work silently did not happen.
		builtin.PushAppNotification(rt.store, rt.loopDefaultAgent, "alert",
			fmt.Sprintf("Loop %q failed %d times", l.Name, attempt),
			truncErr(msg, 300))
		rt.finishTrigger(l.Name, trigger)
	} else if !rt.retryTrigger(l.Name, trigger) {
		queueStep("failed")
		rt.log.Warn("loop failed; its trigger is already done, so NOT retried",
			zap.String("loop", l.Name), zap.Int("attempt", attempt), zap.Error(runErr))
	} else {
		// Retried with its message, not as a bare "retry" that has none.
		t := time.Now().Add(retryDelay(attempt))
		next = &t
		queueStep("failed")
		rt.log.Warn("loop failed; retry scheduled",
			zap.String("loop", l.Name), zap.Int("attempt", attempt),
			zap.Time("retry_at", t), zap.Error(runErr))
	}
	if err := rt.store.FinishLoopRun(runID, l.Name, status, msg, attempt, next); err != nil {
		rt.log.Warn("could not record loop failure", zap.String("loop", l.Name), zap.Error(err))
	}
	if status == "dead" {
		// Nothing will resume this, so the checkpoints are just clutter.
		rt.finishExecution(l.Name, executionID)
	}
}

// actedTrigger is the run's trigger when its run acted, with KARMAX_PEOPLE on.
func (rt *KarmaxRuntime) actedTrigger(loop string, t loopkit.Trigger) (store.LoopTrigger, bool) {
	key := triggerKey(loop, t)
	if key == "" || !circle.Gated() {
		return store.LoopTrigger{}, false
	}
	row, found, err := rt.store.GetLoopTrigger(key)
	return row, err == nil && found && row.Acted
}

// harnessWait reports whether a failure is the harness being unavailable, and how long to wait for it.
func (rt *KarmaxRuntime) harnessWait(err error) (time.Duration, bool) {
	var open harness.ErrBreakerOpen
	if !errors.As(err, &open) && !strings.Contains(err.Error(), "harness unavailable") {
		return 0, false
	}
	wait := 15 * time.Minute
	if rt.harnessBreaker != nil {
		if _, _, rl := rt.harnessBreaker.Status(); rl != nil {
			if _, w := rl.Worst(); w.ResetsAt > 0 {
				if until := time.Until(time.Unix(w.ResetsAt, 0)); until > 0 {
					wait = until + time.Minute
				}
			}
		}
	}
	return wait, true
}

// executionFor returns the execution id this attempt belongs to: a new one for
// a first attempt, the previous one for a retry, so checkpoints carry across.
func (rt *KarmaxRuntime) executionFor(loop string, attempt int) string {
	if attempt > 1 {
		if id, err := rt.store.LoopExecution(loop); err == nil && id != "" {
			if n, err := rt.store.CompletedSteps(id); err == nil && n > 0 {
				rt.log.Info("resuming a loop where it stopped",
					zap.String("loop", loop), zap.Int("steps_done", n), zap.Int("attempt", attempt))
			}
			return id
		}
	}
	id := uuid.New().String()
	if err := rt.store.SetLoopExecution(loop, id); err != nil {
		rt.log.Warn("could not record the loop execution; checkpoints will not carry across attempts",
			zap.String("loop", loop), zap.Error(err))
		return ""
	}
	return id
}

// finishExecution drops the checkpoints once the work is over either way.
func (rt *KarmaxRuntime) finishExecution(loop, executionID string) {
	if executionID == "" {
		return
	}
	if err := rt.store.EndLoopExecution(loop, executionID); err != nil {
		rt.log.Warn("could not clear loop checkpoints", zap.String("loop", loop), zap.Error(err))
	}
}

// executeLoop runs the loop body, converting a panic into an error.
//
// Loop code is third-party — it comes from the marketplace registry — so a nil
// map or a bad index in someone's loop must not take down the daemon that runs
// everything else.
func (rt *KarmaxRuntime) executeLoop(parent context.Context, l loopkit.Loop, trigger loopkit.Trigger, executionID string, sends *runSends) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("loop panicked: %v\n%s", r, debug.Stack())
		}
	}()

	ctx, cancel := context.WithTimeout(parent, loopRunTimeout)
	defer cancel()
	ctx = rt.loopAnswering(ctx, l.Name, trigger) // loopgate.go

	agentID := rt.loopDefaultAgent
	ns := agentID
	if len(rt.cfg.Agents) > 0 && rt.cfg.Agents[0].Memory.Namespace != "" {
		ns = rt.cfg.Agents[0].Memory.Namespace
	}

	k := &loopKit{
		loopName:    l.Name,
		agentID:     agentID,
		namespace:   ns,
		rt:          rt,
		mem:         rt.memory.For(agentID, ns),
		wacliPath:   hostWacli(),
		trigger:     trigger,
		executionID: executionID,
		run:         &loopRunState{},
		sends:       sends,
		shown:       new(memory.Turn),
	}
	rt.log.Info("running loopkit loop",
		zap.String("loop", l.Name), zap.String("trigger", trigger.Kind))
	return l.Run(ctx, k)
}

// resumeInterruptedRuns reschedules work the daemon was killed in the middle
// of, which used to be marked dead and left there.
func (rt *KarmaxRuntime) resumeInterruptedRuns() {
	// Every run that began before this process did was cut off by the
	// restart, however recently it started. The lease cutoff used before
	// missed exactly those: this runs once, at start, so a run a minute old
	// at the restart stayed "running" for good and was never resumed.
	cutoff := rt.startedAt
	if cutoff.IsZero() {
		cutoff = time.Now().Add(-leaseTTL)
	}
	// So did every lease from before, with a run to its name or not.
	if err := rt.store.ReleaseLeasesFrom(cutoff, leaseTTL); err != nil {
		rt.log.Warn("could not release the leases the daemon died with", zap.Error(err))
	}
	runs, err := rt.store.ReapStaleLoopRuns(cutoff)
	if err != nil {
		rt.log.Warn("could not check for interrupted loop runs", zap.Error(err))
		return
	}
	for _, r := range runs {
		// The run's lease died with it. Left in place it refuses the resume
		// below, and every other trigger, until it times out.
		if err := rt.store.ReleaseLoopLease(r.Loop, r.ID); err != nil {
			rt.log.Warn("could not release an interrupted run's lease", zap.String("loop", r.Loop), zap.Error(err))
		}
		// One that had sent something is not begun again, whatever began it.
		n, ok := readNotes(r.Sent)
		n.Entries = rt.withAsked(n.Entries)
		if ok && n.Done {
			rt.closeFinishedRun(r, n)
			continue
		}
		if ok && rt.wouldRepeat(n.Execution, n.Entries) {
			rt.closeSentRun(r, n, "was cut off", "interrupted", "the daemon stopped mid-run")
			continue
		}
		if r.Attempt >= maxAttempts {
			rt.log.Error("a loop run was interrupted after its last attempt; work was NOT done",
				zap.String("loop", r.Loop))
			if r.Sent != "" { // still open: see ReapStaleLoopRuns
				if err := rt.store.FinishLoopRun(r.ID, r.Loop, "interrupted", "the daemon stopped mid-run", r.Attempt, nil); err != nil {
					rt.log.Warn("could not close an interrupted run", zap.String("loop", r.Loop), zap.Error(err))
				}
			}
			continue
		}
		// A run about a message is resumed by replaying that message, from
		// its trigger's row (replayLoopTriggers): a bare retry here would run
		// the loop again with no message at all.
		if r.Trigger == loopkit.TriggerEvent || r.Trigger == loopkit.TriggerWebhook {
			if err := rt.store.FinishLoopRun(r.ID, r.Loop, "interrupted",
				"the daemon stopped mid-run; its message is replayed", r.Attempt, nil); err != nil {
				rt.log.Warn("could not close an interrupted run", zap.String("loop", r.Loop), zap.Error(err))
			}
			continue
		}
		// Soon rather than immediately: a daemon that crashed mid-run may be
		// about to crash again, and a thundering resume makes that worse.
		next := time.Now().Add(retryDelay(r.Attempt))
		if err := rt.store.FinishLoopRun(r.ID, r.Loop, "interrupted",
			"the daemon stopped mid-run", r.Attempt, &next); err != nil {
			rt.log.Warn("could not schedule a resume", zap.String("loop", r.Loop), zap.Error(err))
			continue
		}
		steps, _ := rt.store.CompletedSteps(mustExecution(rt, r.Loop))
		rt.log.Warn("resuming a loop run the daemon interrupted",
			zap.String("loop", r.Loop), zap.Int("attempt", r.Attempt+1),
			zap.Int("steps_already_done", steps), zap.Time("at", next))
	}
}

func mustExecution(rt *KarmaxRuntime, loop string) string {
	id, _ := rt.store.LoopExecution(loop)
	return id
}

// retryWorker dispatches retries whose time has come, and keeps the run history
// from growing without bound.
//
// A ticker rather than a timer per failure: timers die with the process, and
// the whole point is that a retry survives a restart.
func (rt *KarmaxRuntime) retryWorker(ctx context.Context) {
	rt.resumeInterruptedRuns()
	// Agent turns get the same treatment as loop runs, and for the same reason:
	// anything still marked running when this process is only now starting was
	// killed mid-flight.
	rt.resumeInterruptedTurns()
	// Background delegations died with the process that ran them; each is
	// resumed from its journal row, and its result still reaches whoever it
	// was started for.
	rt.resumeDelegations()
	// Last, so a message a request already owns (recovered just above) is
	// not answered a second time: every event a loop was triggered by and
	// never finished with runs again, with its payload.
	rt.replayLoopTriggers(ctx)
	// Sub-agents ran in goroutines that died with the process, so a row still
	// marked running is a lie that would count against the concurrency cap
	// forever.
	if n, err := rt.store.AbandonRunningSubagents(); err != nil {
		rt.log.Warn("could not close abandoned sub-agents", zap.Error(err))
	} else if n > 0 {
		rt.log.Info("closed sub-agents the daemon died during", zap.Int64("count", n))
	}

	tick := time.NewTicker(30 * time.Second)
	prune := time.NewTicker(6 * time.Hour)
	defer tick.Stop()
	defer prune.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-prune.C:
			if _, err := rt.store.PruneLoopRuns(time.Now().AddDate(0, 0, -14)); err != nil {
				rt.log.Warn("could not prune loop run history", zap.Error(err))
			}
			// Dead turns survive the prune: a permanent failure should stay
			// visible rather than ageing quietly out of the table.
			if _, err := rt.store.PruneAgentTurns(time.Now().AddDate(0, 0, -14)); err != nil {
				rt.log.Warn("could not prune agent turn history", zap.Error(err))
			}
			// Only events every subscriber has already read are removed, so a
			// lagging subscriber is never pruned out from under.
			if n, err := rt.store.PruneEventLog(store.DefaultWorkspace, time.Now().AddDate(0, 0, -14)); err != nil {
				rt.log.Warn("could not prune the event log", zap.Error(err))
			} else if n > 0 {
				rt.log.Info("pruned consumed events", zap.Int64("count", n))
			}
			// Only timers that already fired; an armed one is waiting, not stale.
			if _, err := rt.store.PruneTimers(time.Now().AddDate(0, 0, -14)); err != nil {
				rt.log.Warn("could not prune fired timers", zap.Error(err))
			}
			if _, err := rt.store.PruneLoopSteps(time.Now().AddDate(0, 0, -7)); err != nil {
				rt.log.Warn("could not prune loop checkpoints", zap.Error(err))
			}
			if _, err := rt.store.PruneLoopTriggers(time.Now().AddDate(0, 0, -7)); err != nil {
				rt.log.Warn("could not prune loop triggers", zap.Error(err))
			}
			// 90 days of metering: long enough to bill against, short enough
			// not to grow forever.
			if _, err := rt.store.PruneMeter(time.Now().AddDate(0, 0, -90)); err != nil {
				rt.log.Warn("could not prune the capability meter", zap.Error(err))
			}
			// Anything this finds already fell through done, failed, expiry
			// and unpair, so it is the tail, not the common case.
			rt.pruneStaleLyznSessions(lyznSessionStaleCutoff(time.Now()))
		case <-tick.C:
			if rt.bus.Held() {
				continue // they stay due
			}
			rt.tellCutShort()
			due, err := rt.store.DueLoopRetries(time.Now())
			if err != nil {
				rt.log.Warn("could not read due loop retries", zap.Error(err))
				continue
			}
			for _, st := range due {
				l, ok := rt.loopkitLoops[st.Loop]
				if !ok {
					// The loop was uninstalled between the failure and the
					// retry; clear it rather than retrying forever.
					_ = rt.store.ClearLoopRetry(st.Loop)
					continue
				}
				// Cleared before dispatch so the next tick does not dispatch
				// the same retry again while this one is still running.
				if err := rt.store.ClearLoopRetry(st.Loop); err != nil {
					rt.log.Warn("could not clear loop retry", zap.String("loop", st.Loop), zap.Error(err))
					continue
				}
				// A failed run that was about a message is retried with that
				// message; only a run that had none is retried bare.
				if rt.retryLoopTriggers(ctx, l) {
					rt.log.Info("retrying a failed loop's messages", zap.String("loop", st.Loop))
					continue
				}
				rt.log.Info("retrying failed loop",
					zap.String("loop", st.Loop), zap.Int("attempt", st.RetryAttempt+1))
				go rt.runLoopDurable(ctx, l,
					loopkit.Trigger{Kind: "retry"}, st.RetryAttempt+1)
			}
		}
	}
}

// LoopHealth is one loop's standing, as `karmax status` reports it.
type LoopHealth struct {
	Name        string     `json:"name"`
	Schedule    string     `json:"schedule,omitempty"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	LastFailure *time.Time `json:"last_failure,omitempty"`
	ConsecFails int        `json:"consecutive_failures"`
	Running     bool       `json:"running"`
	RetryAt     *time.Time `json:"retry_at,omitempty"`
	// Dark means the loop has not succeeded in long enough that something is
	// wrong even though nothing is currently failing — the state the daemon had
	// no way to express while memory-merge quietly stopped for three days.
	Dark      bool   `json:"dark"`
	LastError string `json:"last_error,omitempty"`
	// Broken is a recipe file that does not load, so it never runs.
	Broken bool `json:"broken,omitempty"`
}

// LoopHealthReport returns the standing of every registered loop and recipe.
//
// Registered rather than only-those-with-history on purpose: a loop that has
// never run at all is exactly the case worth surfacing, and joining from the
// state table alone would leave it out.
func (rt *KarmaxRuntime) LoopHealthReport() ([]LoopHealth, error) {
	states, err := rt.store.LoopStates()
	if err != nil {
		return nil, err
	}
	byName := make(map[string]store.LoopState, len(states))
	for _, s := range states {
		byName[s.Loop] = s
	}

	now := time.Now()
	out := make([]LoopHealth, 0, len(rt.loopkitLoops))
	for name, l := range rt.loopkitLoops {
		out = append(out, loopStanding(name, l.Schedule, byName, now, rt.startedAt))
	}
	out = append(out, rt.recipeHealth(byName, now)...)
	sortLoopHealth(out)
	return out, nil
}

// isDark decides whether a scheduled loop has been quiet for too long.
//
// The threshold comes from the loop's own schedule rather than a fixed number,
// because "@every 2m" silent for an hour and "@every 12h" silent for an hour
// are very different events. Three missed intervals is the signal: one is a
// blip, three is a pattern.
//
// Measured from the later of the last success and the daemon's start. A loop
// that has never succeeded because the process came up ninety seconds ago has
// not gone dark — it has not had a turn yet, and reporting it as broken on
// every restart is how a health page teaches people to ignore it.
func isDark(schedule loopkit.Schedule, lastSuccess *time.Time, seen bool, now, since time.Time) bool {
	interval, ok := scheduleInterval(schedule)
	if !ok {
		return false // manual and event-driven loops are not expected to tick
	}
	quietSince := since
	if seen && lastSuccess != nil && lastSuccess.After(quietSince) {
		quietSince = *lastSuccess
	}
	return now.Sub(quietSince) > 3*interval
}

// scheduleInterval reads the interval form. A cron spec returns false: its
// period is not a duration, and guessing one would raise false alarms against
// a loop that legitimately runs once a day.
func scheduleInterval(schedule loopkit.Schedule) (time.Duration, bool) {
	every := strings.TrimSpace(schedule.Every)
	if every == "" {
		return 0, false
	}
	d, err := time.ParseDuration(every)
	if err != nil || d <= 0 {
		return 0, false
	}
	return d, true
}

// renderSchedule describes a schedule for display.
func renderSchedule(s loopkit.Schedule) string {
	switch {
	case strings.TrimSpace(s.Every) != "":
		return "@every " + strings.TrimSpace(s.Every)
	case strings.TrimSpace(s.Cron) != "":
		return strings.TrimSpace(s.Cron)
	default:
		return ""
	}
}

func sortLoopHealth(hs []LoopHealth) {
	// Worst first: dark, then failing, then healthy. An operator reading this
	// wants the problems at the top, not alphabetical order.
	rank := func(h LoopHealth) int {
		switch {
		case h.Dark, h.Broken:
			return 0
		case h.ConsecFails > 0:
			return 1
		default:
			return 2
		}
	}
	for i := range hs {
		for j := i + 1; j < len(hs); j++ {
			if rank(hs[j]) < rank(hs[i]) ||
				(rank(hs[j]) == rank(hs[i]) && hs[j].Name < hs[i].Name) {
				hs[i], hs[j] = hs[j], hs[i]
			}
		}
	}
}

func truncErr(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// hostWacli locates the wacli binary, matching what the rest of the runtime uses.
func hostWacli() string { return hostpaths.Wacli() }

// partialWorkFailure is a loop failure that happened after the run had already
// put messages in front of people. Retrying one repeats those sends.
type partialWorkFailure struct {
	err   error
	sends int
}

func (p *partialWorkFailure) Error() string {
	return fmt.Sprintf("%v (after %d outbound send(s))", p.err, p.sends)
}
func (p *partialWorkFailure) Unwrap() error { return p.err }
