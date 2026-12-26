package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// sender is a loop with one step that must happen once per message, counted by
// the message that did it.
type sender struct {
	mu    sync.Mutex
	sent  map[string]int
	ran   map[string]int
	fail  map[string]bool
	awake string // the event kind it waits for after its step, if any
}

func newSender() *sender {
	return &sender{sent: map[string]int{}, ran: map[string]int{}, fail: map[string]bool{}}
}

func (s *sender) loop() loopkit.Loop {
	return loopkit.Loop{Name: "chat", Run: func(ctx context.Context, k loopkit.Kit) error {
		id, _ := k.Trigger().Payload["event_id"].(string)
		if _, err := k.Step("send", func() (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.sent[id]++
			return id, nil
		}); err != nil {
			return err
		}
		if s.awake != "" && (id == "parks" || store.IsResumeEventID(id)) {
			if _, err := k.(*loopKit).Await(ctx, "wait", loopkit.AwaitSpec{Event: s.awake}); err != nil {
				return err
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.ran[id]++
		if s.fail[id] {
			return errors.New("no luck")
		}
		return nil
	}}
}

func (s *sender) counts(id string) (sent, ran int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[id], s.ran[id]
}

func (s *sender) setFail(id string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[id] = fail
}

func senderRuntime(t *testing.T) (*KarmaxRuntime, *sender, loopkit.Loop) {
	t.Helper()
	rt, s := loopRuntime(t), newSender()
	l := s.loop()
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	return rt, s, l
}

func inChat(id string) loopkit.Trigger {
	return sourceEvent(id, "gchat", "me@example.com/spaces/A", nil)
}

func own(t *testing.T, rt *KarmaxRuntime, trig loopkit.Trigger) {
	t.Helper()
	if err := rt.ownLoopTrigger("chat", trig); err != nil {
		t.Fatal(err)
	}
}

func holdLoop(t *testing.T, rt *KarmaxRuntime) {
	t.Helper()
	if got, err := rt.store.AcquireLoopLease("chat", "other", time.Minute); err != nil || !got {
		t.Fatal("no lease", err)
	}
}

func freeLoop(t *testing.T, rt *KarmaxRuntime, l loopkit.Loop) {
	t.Helper()
	if err := rt.store.ReleaseLoopLease("chat", "other"); err != nil {
		t.Fatal(err)
	}
	rt.drainPending(context.Background(), l)
}

func allClosed(t *testing.T, rt *KarmaxRuntime) {
	t.Helper()
	waitUntil(t, "every trigger to close and the loop to be free", func() bool {
		open, err := rt.store.OpenLoopTriggers("chat")
		if err != nil || len(open) != 0 || rt.pending.waiting("chat") != 0 {
			return false
		}
		got, err := rt.store.AcquireLoopLease("chat", "check", time.Minute)
		return err == nil && got && rt.store.ReleaseLoopLease("chat", "check") == nil
	})
}

// park runs a message that ends up waiting for the event kind "answered".
func park(t *testing.T, rt *KarmaxRuntime, s *sender, l loopkit.Loop) (event string) {
	t.Helper()
	s.awake = "answered"
	own(t, rt, inChat("parks"))
	rt.runLoopDurable(context.Background(), l, inChat("parks"), 1)
	w, err := rt.store.PendingWaiters("answered")
	if err != nil || len(w) != 1 {
		t.Fatalf("waiters = %+v, %v", w, err)
	}
	return store.ResumeEventID(w[0].ID)
}

func onQueueStep(t *testing.T, f func(step string)) {
	t.Helper()
	was := stepHook.Swap(&f)
	t.Cleanup(func() { stepHook.Store(was) })
}

// A woken run that finds its loop busy and a new message of the same chat both
// wait, whichever came first, and each runs on its own execution.
func TestAWokenRunAndANewMessageBothWait(t *testing.T) {
	for _, first := range []string{"woken", "message"} {
		t.Run(first+" first", func(t *testing.T) {
			rt, s, l := senderRuntime(t)
			woken := park(t, rt, s, l)
			holdLoop(t, rt)
			message := func() {
				own(t, rt, inChat("new"))
				rt.runLoopDurable(context.Background(), l, inChat("new"), 1)
			}
			wake := func() {
				// The answer comes from the same chat.
				rt.resolveWaiters(context.Background(), "", "answered", inChat("the-answer").Payload)
				waitUntil(t, "the woken run to be queued", func() bool {
					return triggerStatus(t, rt, l.Name, woken).Status == store.LoopTriggerQueued
				})
			}
			if first == "woken" {
				wake()
				message()
			} else {
				message()
				wake()
			}
			if n := waitingRuns(rt, l); n != 2 {
				t.Fatalf("%d runs wait, want both", n)
			}
			freeLoop(t, rt, l)
			allClosed(t, rt)
			if sent, ran := s.counts(woken); sent != 0 || ran != 1 {
				t.Errorf("the woken run sent again %d time(s) and finished %d time(s)", sent, ran)
			}
			if sent, ran := s.counts("new"); sent != 1 || ran != 1 {
				t.Errorf("the new message was sent for %d time(s) and finished %d time(s)", sent, ran)
			}
		})
	}
}

// waitingRuns counts the runs that wait for a loop. One that looks whether the
// loop is free has the oldest of them in hand, out of the queue, under start.
func waitingRuns(rt *KarmaxRuntime, l loopkit.Loop) int {
	rt.pending.start.Lock()
	defer rt.pending.start.Unlock()
	return rt.pending.waiting(l.Name)
}

// A woken run looks at its busy loop once more after its row says it is queued,
// with the message that waited longer in hand. That one is not lost, not even
// if the loop is freed right then.
func TestARunInHandWhileTheLoopIsBusyStillWaits(t *testing.T) {
	for _, freed := range []bool{false, true} {
		t.Run(fmt.Sprintf("freed meanwhile %v", freed), func(t *testing.T) {
			rt, s, l := senderRuntime(t)
			woken := park(t, rt, s, l)
			holdLoop(t, rt)
			own(t, rt, inChat("new"))
			rt.runLoopDurable(context.Background(), l, inChat("new"), 1)

			inHand, goOn := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(goOn) })
			defer release()
			var queued atomic.Bool
			var once sync.Once
			onQueueStep(t, func(step string) {
				switch {
				case step == "queued":
					queued.Store(true)
				case step == "in hand" && queued.Load():
					once.Do(func() { close(inHand); <-goOn })
				}
			})
			rt.resolveWaiters(context.Background(), "", "answered", inChat("the-answer").Payload)
			select {
			case <-inHand:
			case <-time.After(20 * time.Second):
				t.Fatal("the woken run did not look at the loop again")
			}
			if st := triggerStatus(t, rt, l.Name, woken).Status; st != store.LoopTriggerQueued {
				t.Fatalf("the woken run's row is %s", st)
			}
			if n := rt.pending.waiting(l.Name); n != 1 {
				t.Fatalf("%d runs in the queue, want one, and the other in hand", n)
			}
			if freed {
				freeLoop(t, rt, l)
				release()
			} else {
				release()
				if n := waitingRuns(rt, l); n != 2 {
					t.Fatalf("%d runs wait, want both", n)
				}
				freeLoop(t, rt, l)
			}
			allClosed(t, rt)
			for _, id := range []string{woken, "new"} {
				if _, ran := s.counts(id); ran != 1 {
					t.Errorf("%s finished %d time(s)", id, ran)
				}
			}
		})
	}
}

// A restart while a woken run waits for its loop: its waiter is resolved and
// wakes nobody again, so the trigger it left brings it back, on its steps.
func TestAWokenRunThatWaitsOutlivesARestart(t *testing.T) {
	before, s, l := senderRuntime(t)
	woken := park(t, before, s, l)
	holdLoop(t, before)
	before.resolveWaiters(context.Background(), "", "answered", map[string]any{"text": "yes"})
	waitUntil(t, "the woken run to be queued", func() bool {
		return triggerStatus(t, before, l.Name, woken).Status == store.LoopTriggerQueued
	})
	if err := before.store.ReleaseLoopLease(l.Name, "other"); err != nil {
		t.Fatal(err)
	}

	rt := restartWith(t, before, l)
	rt.replayLoopTriggers(context.Background())
	allClosed(t, rt)
	if sent, ran := s.counts(woken); sent != 0 || ran != 1 {
		t.Errorf("after the restart it sent again %d time(s) and finished %d time(s)", sent, ran)
	}
}

// A wait that ran out leaves the same trigger as one that was answered.
func TestAnExpiredWaitLeavesItsRunATrigger(t *testing.T) {
	rt := loopRuntime(t)
	past := time.Now().Add(-time.Hour)
	if err := rt.store.ArmWaiter(store.Waiter{ID: "w", ExecutionID: "exec-1", Loop: "chat", Step: "wait", EventKind: "answered", ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	if got, err := rt.store.ExpireWaiters(time.Now()); err != nil || len(got) != 1 {
		t.Fatalf("expired %+v, %v", got, err)
	}
	row := triggerStatus(t, rt, "chat", store.ResumeEventID("w"))
	if row.Status != store.LoopTriggerPending || row.Execution != "exec-1" {
		t.Errorf("the row is %+v", row)
	}
}

// A woken run that fails is retried on its own steps.
func TestAWokenRunThatFailsIsRetriedOnItsSteps(t *testing.T) {
	rt, s, l := senderRuntime(t)
	woken := park(t, rt, s, l)
	s.setFail(woken, true)
	rt.resolveWaiters(context.Background(), "", "answered", map[string]any{"text": "yes"})
	waitUntil(t, "the woken run to fail", func() bool {
		return triggerStatus(t, rt, l.Name, woken).Status == store.LoopTriggerRetry
	})
	s.setFail(woken, false)
	if !rt.retryLoopTriggers(context.Background(), l) {
		t.Fatal("nothing to retry")
	}
	allClosed(t, rt)
	if sent, ran := s.counts(woken); sent != 0 || ran != 2 {
		t.Errorf("sent again %d time(s), ran %d time(s)", sent, ran)
	}
}

// The note that a message waits comes after its run has failed: the row stays
// due its retry. A retry that finds the loop busy does wait.
func TestALateQueuedNoteLeavesTheRetry(t *testing.T) {
	rt, s, l := senderRuntime(t)
	s.setFail("m", true)
	own(t, rt, inChat("m"))
	holdLoop(t, rt)
	var once sync.Once
	onQueueStep(t, func(step string) {
		if step == "queued" {
			once.Do(func() {
				freeLoop(t, rt, l)
				waitUntil(t, "the message to fail", func() bool {
					st, err := rt.store.LoopStates()
					return err == nil && len(st) == 1 && st[0].NextRetryAt != nil
				})
			})
		}
	})
	rt.runLoopDurable(context.Background(), l, inChat("m"), 1)
	if got := triggerStatus(t, rt, l.Name, "m").Status; got != store.LoopTriggerRetry {
		t.Fatalf("after the late note the message is %q", got)
	}

	waitUntil(t, "the failed run to let go", func() bool {
		got, err := rt.store.AcquireLoopLease(l.Name, "other", time.Minute)
		return err == nil && got
	})
	rt.runLoopDurable(context.Background(), l, inChat("m"), 2)
	if got := triggerStatus(t, rt, l.Name, "m").Status; got != store.LoopTriggerQueued {
		t.Errorf("a retry that waits is %q", got)
	}
}

// One message's run neither takes another's retry time nor its execution.
func TestAnotherMessagesRunLeavesARetryAlone(t *testing.T) {
	rt, s, l := senderRuntime(t)
	other := sourceEvent("b", "gchat", "me@example.com/spaces/B", nil)
	s.setFail("a", true)
	own(t, rt, inChat("a"))
	own(t, rt, other)
	rt.runLoopDurable(context.Background(), l, inChat("a"), 1)
	rt.runLoopDurable(context.Background(), l, other, 1)
	if due, err := rt.store.DueLoopRetries(time.Now().Add(time.Hour)); err != nil || len(due) != 1 {
		t.Fatalf("due retries %+v, %v: nobody comes for the first message", due, err)
	}
	s.setFail("a", false)
	rt.retryLoopTriggers(context.Background(), l)
	allClosed(t, rt)
	if sent, ran := s.counts("a"); sent != 1 || ran != 2 {
		t.Errorf("the first message was sent for %d time(s) in %d runs", sent, ran)
	}
	if st, err := rt.store.LoopStates(); err != nil || st[0].NextRetryAt != nil {
		t.Errorf("a retry is still due with no message waiting: %+v, %v", st, err)
	}
}

// An older message's retry does not push a newer one of its chat out of the
// queue: the newer one's pass closes the older, and not the reverse.
func TestAnOlderRetryDoesNotDisplaceANewerMessage(t *testing.T) {
	rt, s, l := senderRuntime(t)
	s.setFail("old", true)
	own(t, rt, inChat("old"))
	rt.runLoopDurable(context.Background(), l, inChat("old"), 1)
	holdLoop(t, rt)
	own(t, rt, inChat("new"))
	rt.runLoopDurable(context.Background(), l, inChat("new"), 1)
	rt.runLoopDurable(context.Background(), l, inChat("old"), 2)
	freeLoop(t, rt, l)
	allClosed(t, rt)
	if _, ran := s.counts("new"); ran != 1 {
		t.Errorf("the newer message ran %d time(s)", ran)
	}
}

// A message whose row a newer one's pass closed does not run from the queue.
func TestAMessageAnsweredWhileItWaitedDoesNotRun(t *testing.T) {
	rt, s, l := senderRuntime(t)
	own(t, rt, inChat("old"))
	own(t, rt, inChat("new"))
	holdLoop(t, rt)
	rt.runLoopDurable(context.Background(), l, inChat("old"), 1)
	rt.finishTrigger(l.Name, inChat("new")) // the pass that held the loop
	if err := rt.store.ReleaseLoopLease(l.Name, "other"); err != nil {
		t.Fatal(err)
	}
	for _, r := range rt.pending.take(l.Name) {
		rt.runLoopOn(context.Background(), l, r.Trigger, r.attempt, r.execution)
	}
	if _, ran := s.counts("old"); ran != 0 {
		t.Errorf("it ran %d time(s) after it was answered", ran)
	}
}

// A webhook that finds its loop busy waits too: its row says it is still owed.
func TestAWebhookWaitsForABusyLoop(t *testing.T) {
	rt, s, l := senderRuntime(t)
	hook := loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"event_id": "hook", "route": "r"}}
	own(t, rt, hook)
	holdLoop(t, rt)
	rt.runLoopDurable(context.Background(), l, hook, 1)
	freeLoop(t, rt, l)
	allClosed(t, rt)
	if _, ran := s.counts("hook"); ran != 1 {
		t.Errorf("the webhook ran %d time(s)", ran)
	}
}
