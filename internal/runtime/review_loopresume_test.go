package runtime

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Killed after a woken run finished and its steps were cleared, before its
// trigger closed: the replay must not do the finished steps again.
func TestReviewResumeKilledBetweenStepsAndTrigger(t *testing.T) {
	before, s, l := senderRuntime(t)
	woken := park(t, before, s, l)
	w, err := before.store.PendingWaiters("answered")
	if err != nil || len(w) != 1 {
		t.Fatal(w, err)
	}
	if won, err := before.store.ResolveWaiter(w[0].ID, `{"text":"yes"}`); err != nil || !won {
		t.Fatal(won, err)
	}
	if _, begun, err := before.store.BeginLoopTrigger(store.LoopTriggerKey(l.Name, woken), 2, ""); err != nil || !begun {
		t.Fatal(begun, err)
	}
	before.finishExecution(l.Name, w[0].ExecutionID) // and here the daemon dies

	rt := restartWith(t, before, l)
	rt.replayLoopTriggers(context.Background())
	allClosed(t, rt)
	if sent, _ := s.counts(woken); sent != 0 {
		t.Errorf("the step done before the wait ran again %d time(s)", sent)
	}
}

// The same stop for a plain message.
func TestReviewMessageKilledBetweenStepsAndTrigger(t *testing.T) {
	before, s, l := senderRuntime(t)
	own(t, before, inChat("m"))
	id, begun, err := before.store.BeginLoopTrigger(store.LoopTriggerKey(l.Name, "m"), 1, "exec-m")
	if err != nil || !begun {
		t.Fatal(begun, err)
	}
	s.sent["m"] = 1 // the run did its step and saved it
	if err := before.store.SaveLoopStep(id, l.Name, "send", "m"); err != nil {
		t.Fatal(err)
	}
	before.finishExecution(l.Name, id) // and here the daemon dies

	rt := restartWith(t, before, l)
	rt.replayLoopTriggers(context.Background())
	allClosed(t, rt)
	if sent, _ := s.counts("m"); sent != 1 {
		t.Errorf("sent %d time(s)", sent)
	}
}

// Killed with the lease taken and no run recorded yet: the next start must
// still run the message without waiting for another one to arrive.
func TestReviewKilledWithTheLeaseAndNoRun(t *testing.T) {
	const left = 5 * time.Second // of the dead run's lease
	before, s, l := senderRuntime(t)
	own(t, before, inChat("m"))
	if got, err := before.store.AcquireLoopLease(l.Name, "dead-run", left); err != nil || !got {
		t.Fatal(got, err)
	}
	rt := restartWith(t, before, l)
	rt.startedAt = time.Now()
	rt.resumeInterruptedRuns()
	rt.replayLoopTriggers(context.Background())
	waitUntil(t, "the message to wait", func() bool { return rt.pending.waiting(l.Name) == 1 })
	time.Sleep(3 * left)
	if _, ran := s.counts("m"); ran != 1 {
		t.Errorf("ran %d time(s) long after the dead lease ran out; row %q", ran, triggerStatus(t, rt, l.Name, "m").Status)
	}
}

// Runs that wait are taken oldest first.
func TestReviewWaitingRunsKeepTheirOrder(t *testing.T) {
	const rounds, n = 20, 5
	first, last := 0, 0
	for range rounds {
		rt := loopRuntime(t)
		var mu sync.Mutex
		var order []string
		l := loopkit.Loop{Name: "chat", Run: func(_ context.Context, k loopkit.Kit) error {
			id, _ := k.Trigger().Payload["event_id"].(string)
			mu.Lock()
			order = append(order, id)
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
			return nil
		}}
		rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
		holdLoop(t, rt)
		for i := range n { // woken runs of one conversation, in the order they were answered
			trig := inChat(store.ResumeEventID(fmt.Sprint(i)))
			own(t, rt, trig)
			rt.runLoopDurable(context.Background(), l, trig, 1)
		}
		freeLoop(t, rt, l)
		allClosed(t, rt)
		mu.Lock()
		if len(order) != n {
			t.Fatalf("ran %v", order)
		}
		switch store.ResumeEventID("0") {
		case order[0]:
			first++
		case order[n-1]:
			last++
		}
		mu.Unlock()
	}
	t.Logf("the oldest of %d ran first in %d and last in %d of %d rounds", n, first, last, rounds)
	if first != rounds {
		t.Errorf("the oldest waiting run was first only %d of %d times, and last %d times", first, rounds, last)
	}
}

// A conversation that never stops writing does not keep an older waiting run out.
func TestReviewAWaitingRunIsNotStarved(t *testing.T) {
	rt := loopRuntime(t)
	var mu sync.Mutex
	runs, at, next := 0, 0, 0
	var l loopkit.Loop
	l = loopkit.Loop{Name: "chat", Run: func(_ context.Context, k loopkit.Kit) error {
		id, _ := k.Trigger().Payload["event_id"].(string)
		mu.Lock()
		runs++
		if id == "old" {
			at = runs
		}
		more := at == 0 && runs < 200
		next++
		n := next
		mu.Unlock()
		if more { // two newer messages of other chats arrive during every run
			for _, c := range []string{"x", "y"} {
				trig := sourceEvent(fmt.Sprintf("%s%d", c, n), "gchat", "me@example.com/spaces/"+c, nil)
				if err := rt.ownLoopTrigger("chat", trig); err == nil {
					rt.runLoopDurable(context.Background(), l, trig, 1)
				}
			}
		}
		return nil
	}}
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	holdLoop(t, rt)
	for _, id := range []string{"old", "x0"} {
		trig := sourceEvent(id, "gchat", "me@example.com/spaces/"+id, nil)
		own(t, rt, trig)
		rt.runLoopDurable(context.Background(), l, trig, 1)
	}
	freeLoop(t, rt, l)
	deadline := time.Now().Add(60 * time.Second)
	for {
		mu.Lock()
		done := at > 0 || runs >= 200
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	allClosed(t, rt)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("the oldest waiting run was run number %d of %d", at, runs)
	if at == 0 || at > 20 {
		t.Errorf("the oldest waiting run was run number %d of %d", at, runs)
	}
}

// Two webhooks waiting for one busy loop each run, once, and one delivered
// again by the bus runs no second time.
func TestReviewBusyWebhooksRunOnceEach(t *testing.T) {
	rt, s, l := senderRuntime(t)
	hook := func(id string) loopkit.Trigger {
		return loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"event_id": id, "route": "r", "body": "same"}}
	}
	holdLoop(t, rt)
	for _, id := range []string{"h1", "h2", "h1"} {
		if err := rt.deliverToLoops(context.Background(), []string{l.Name}, hook(id)); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "both to wait", func() bool { return rt.pending.waiting(l.Name) == 2 })
	freeLoop(t, rt, l)
	allClosed(t, rt)
	for _, id := range []string{"h1", "h2"} {
		if _, ran := s.counts(id); ran != 1 {
			t.Errorf("%s ran %d time(s)", id, ran)
		}
	}
}

// What the older binary does with a woken run's row: it knows no execution
// column, so its replay asks loop_state which execution to continue.
func TestReviewGoingBackKeepsAWokenRunsSteps(t *testing.T) {
	rt, s, l := senderRuntime(t)
	woken := park(t, rt, s, l)
	w, _ := rt.store.PendingWaiters("answered")
	if won, err := rt.store.ResolveWaiter(w[0].ID, `{"text":"yes"}`); err != nil || !won {
		t.Fatal(won, err)
	}
	row := triggerStatus(t, rt, l.Name, woken)
	if got := rt.executionFor(l.Name, row.Attempts+1); got != w[0].ExecutionID {
		t.Errorf("the older binary runs it on a new execution, so its finished steps repeat")
	}
}
