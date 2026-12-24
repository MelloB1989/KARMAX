package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Independent review of af478244. Each test states what should hold and fails
// where it does not.

// Many messages, each queued against runs that end at once: each runs once,
// never two at a time, and every row closes.
func TestReviewLoopQueueManyMessagesRunOnceEach(t *testing.T) {
	const n = 60
	rt := loopRuntime(t)
	var mu sync.Mutex
	ran, now, most := map[string]int{}, 0, 0
	l := loopkit.Loop{Name: "chat", Run: func(_ context.Context, k loopkit.Kit) error {
		id, _ := k.Trigger().Payload["event_id"].(string)
		mu.Lock()
		ran[id]++
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
		return nil
	}}
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	for i := range n {
		id := fmt.Sprint("m", i)
		if err := rt.deliverToLoops(context.Background(), []string{l.Name}, sourceEvent(id, "gchat", "me@example.com/spaces/"+id, nil)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		open, err := rt.store.OpenLoopTriggers(l.Name)
		if err == nil && len(open) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d messages never closed", len(open))
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for i := range n {
		if id := fmt.Sprint("m", i); ran[id] != 1 {
			t.Errorf("%s ran %d times", id, ran[id])
		}
	}
	if most != 1 {
		t.Errorf("%d runs at once", most)
	}
}

// A run resumed on its execution while its loop is busy keeps its finished
// steps when it is run from the queue.
func TestReviewLoopQueueAResumedRunKeepsItsSteps(t *testing.T) {
	rt := loopRuntime(t)
	var mu sync.Mutex
	sent, runs := 0, 0
	l := loopkit.Loop{Name: "chat", Run: func(_ context.Context, k loopkit.Kit) error {
		_, err := k.Step("send", func() (string, error) {
			mu.Lock()
			defer mu.Unlock()
			sent++
			return "sent", nil
		})
		mu.Lock()
		runs++
		mu.Unlock()
		return err
	}}
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	if err := rt.store.SaveLoopStep("exec-1", l.Name, "send", "sent"); err != nil {
		t.Fatal(err)
	}
	if got, err := rt.store.AcquireLoopLease(l.Name, "other", time.Minute); err != nil || !got {
		t.Fatal("no lease", err)
	}
	old := queueStep
	t.Cleanup(func() { queueStep = old })
	queueStep = func(step string) {
		if step == "queued" { // the other run ends now
			_ = rt.store.ReleaseLoopLease(l.Name, "other")
		}
	}
	resumed := sourceEvent("ev", "gchat", "me@example.com/spaces/A", nil)
	resumed.Payload["resumed"] = true
	rt.runLoopOn(context.Background(), l, resumed, 2, "exec-1")
	waitUntil(t, "the resumed run", func() bool { mu.Lock(); defer mu.Unlock(); return runs > 0 })
	time.Sleep(50 * time.Millisecond)
	if sent != 0 {
		t.Errorf("a step done before the wait ran again %d time(s)", sent)
	}
}

// The late "queued" note comes after the message's run has already failed: its
// retry still finds the message.
func TestReviewLoopQueueALateNoteKeepsTheRetry(t *testing.T) {
	rt := loopRuntime(t)
	l := loopkit.Loop{Name: "chat", Run: func(context.Context, loopkit.Kit) error { return errors.New("no luck") }}
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	trig := sourceEvent("m", "gchat", "me@example.com/spaces/A", nil)
	if err := rt.ownLoopTrigger(l.Name, trig); err != nil {
		t.Fatal(err)
	}
	if got, err := rt.store.AcquireLoopLease(l.Name, "other", time.Minute); err != nil || !got {
		t.Fatal("no lease", err)
	}
	old := queueStep
	t.Cleanup(func() { queueStep = old })
	var once sync.Once
	queueStep = func(step string) {
		if step != "queued" {
			return
		}
		once.Do(func() { // the other run ends, takes the message, and it fails
			_ = rt.store.ReleaseLoopLease(l.Name, "other")
			rt.drainPending(context.Background(), l)
			waitUntil(t, "the message to fail", func() bool {
				st, err := rt.store.LoopStates()
				return err == nil && len(st) == 1 && st[0].NextRetryAt != nil
			})
		})
	}
	rt.runLoopDurable(context.Background(), l, trig, 1)
	if got := triggerStatus(t, rt, l.Name, "m").Status; got != store.LoopTriggerRetry {
		t.Errorf("the message is %q, so its due retry runs without it", got)
	}
}
