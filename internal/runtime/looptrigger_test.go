package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// A loop's triggering event is owned from delivery: a crash at any point
// before its run ends — while the workflow triaged it, while it waited for a
// busy loop, before it reached the full agent — replays it on the next start,
// with its message, once.

// recordingLoop is a loop that remembers what each run was triggered by.
type recordingLoop struct {
	mu   sync.Mutex
	runs []loopkit.Trigger
	fail error
}

func (r *recordingLoop) loop(name string) loopkit.Loop {
	return loopkit.Loop{Name: name, Run: func(_ context.Context, k loopkit.Kit) error {
		r.mu.Lock()
		r.runs = append(r.runs, k.Trigger())
		err := r.fail
		r.mu.Unlock()
		return err
	}}
}

func (r *recordingLoop) got() []loopkit.Trigger {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]loopkit.Trigger(nil), r.runs...)
}

func groupMessage(eventID string) loopkit.Trigger {
	return loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
		"event_id": eventID, "event_kind": "comms.message", "channel_id": "120363000000000001@g.us",
		"content": "@karmax make the Northwind deck", payloadEventAt: time.Now().UTC().Format(time.RFC3339Nano),
	}}
}

// restartWith is a new daemon on the same database, with the loop installed.
func restartWith(t *testing.T, before *KarmaxRuntime, l loopkit.Loop) *KarmaxRuntime {
	t.Helper()
	rt := loopRuntime(t)
	rt.store = before.store
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	return rt
}

func triggerStatus(t *testing.T, rt *KarmaxRuntime, loop, eventID string) store.LoopTrigger {
	t.Helper()
	row, found, err := rt.store.GetLoopTrigger(store.LoopTriggerKey(loop, eventID))
	if err != nil || !found {
		t.Fatalf("no trigger row for %s/%s: %v", loop, eventID, err)
	}
	return row
}

// Killed after the event was delivered and before the run did anything — the
// window in which the subscriber had returned and the bus moved on. The next
// start runs the loop with that message, once.
func TestAnEventDeliveredBeforeACrashIsReplayedWithItsMessage(t *testing.T) {
	before := loopRuntime(t)
	if err := before.ownLoopTrigger("chat-monitor", groupMessage("ev-1")); err != nil {
		t.Fatal(err)
	}

	rec := &recordingLoop{}
	rt := restartWith(t, before, rec.loop("chat-monitor"))
	rt.replayLoopTriggers(context.Background())
	waitUntil(t, "the replay", func() bool { return len(rec.got()) == 1 })
	waitUntil(t, "the trigger to close", func() bool {
		return triggerStatus(t, rt, "chat-monitor", "ev-1").Status == store.LoopTriggerDone
	})
	got := rec.got()[0]
	if got.Kind != loopkit.TriggerEvent || got.Payload["content"] != "@karmax make the Northwind deck" || got.Payload["replayed"] != true {
		t.Errorf("replayed as %+v, want the message, marked replayed", got)
	}

	rt.replayLoopTriggers(context.Background())
	time.Sleep(50 * time.Millisecond)
	if n := len(rec.got()); n != 1 {
		t.Errorf("a second start replayed it again (%d runs)", n)
	}
}

// The subscriber owns the event before it returns, and a redelivery of the
// same event (the bus is at-least-once) starts no second run.
func TestDeliveringAnEventToALoopOwnsItFirstAndOnlyOnce(t *testing.T) {
	rt := loopRuntime(t)
	rec := &recordingLoop{}
	l := rec.loop("chat-monitor")
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	trig := groupMessage("ev-9")

	if err := rt.deliverToLoops(context.Background(), []string{l.Name, "not-installed"}, trig); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := rt.store.GetLoopTrigger(store.LoopTriggerKey(l.Name, "ev-9")); !found {
		t.Fatal("the event was not owned when the subscriber returned")
	}
	waitUntil(t, "the run", func() bool { return len(rec.got()) == 1 })
	if err := rt.deliverToLoops(context.Background(), []string{l.Name}, trig); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(rec.got()); n != 1 {
		t.Errorf("a redelivered event ran the loop %d times", n)
	}
}

// Killed mid-run, while the loop was working on the message: the same.
func TestAnEventWhoseRunWasCutOffIsReplayed(t *testing.T) {
	before := loopRuntime(t)
	trig := groupMessage("ev-2")
	if err := before.ownLoopTrigger("chat-monitor", trig); err != nil {
		t.Fatal(err)
	}
	before.markTrigger("chat-monitor", trig, store.LoopTriggerRunning, true)

	rec := &recordingLoop{}
	rt := restartWith(t, before, rec.loop("chat-monitor"))
	rt.replayLoopTriggers(context.Background())
	waitUntil(t, "the replay", func() bool { return len(rec.got()) == 1 })
	if a := triggerStatus(t, rt, "chat-monitor", "ev-2").Attempts; a < 2 {
		t.Errorf("attempts = %d, want the replay counted", a)
	}
}

// Killed while the message waited for a busy loop: the queue was memory, the
// row was not.
func TestAnEventQueuedBehindABusyLoopSurvivesACrash(t *testing.T) {
	before := loopRuntime(t)
	trig := groupMessage("ev-3")
	if err := before.ownLoopTrigger("chat-monitor", trig); err != nil {
		t.Fatal(err)
	}
	before.markTrigger("chat-monitor", trig, store.LoopTriggerQueued, false)

	rec := &recordingLoop{}
	rt := restartWith(t, before, rec.loop("chat-monitor"))
	rt.replayLoopTriggers(context.Background())
	waitUntil(t, "the replay", func() bool { return len(rec.got()) == 1 })
}

// A run that had already sent something is not replayed — that would say it
// again in other words — and the operator is told instead. One that handed
// its message to a request that still exists is that request's: the request
// is recovered, the message not replayed into a second one.
func TestAReplayNeverRepeatsWhatARunDidOrOwnedElsewhere(t *testing.T) {
	before := loopRuntime(t)
	acted, owned := groupMessage("ev-4"), groupMessage("ev-5")
	for _, tr := range []loopkit.Trigger{acted, owned} {
		if err := before.ownLoopTrigger("chat-monitor", tr); err != nil {
			t.Fatal(err)
		}
	}
	before.markTriggerActed("chat-monitor", acted)
	before.setTriggerOwner("chat-monitor", owned, "ask-77")
	if _, err := before.store.StartAgentTurn(store.AgentTurn{ID: "t", AgentID: "agent-1", EventID: "ask-77",
		EventKind: "request.ask", Attempt: 1}); err != nil {
		t.Fatal(err)
	}

	rec := &recordingLoop{}
	rt := restartWith(t, before, rec.loop("chat-monitor"))
	rt.replayLoopTriggers(context.Background())
	time.Sleep(100 * time.Millisecond)
	if n := len(rec.got()); n != 0 {
		t.Fatalf("replayed %d triggers that must not be", n)
	}
	for _, id := range []string{"ev-4", "ev-5"} {
		if st := triggerStatus(t, rt, "chat-monitor", id).Status; st != store.LoopTriggerDone {
			t.Errorf("%s left %q", id, st)
		}
	}
	notes, _ := rt.store.ListNotifications(10)
	if len(notes) != 1 {
		t.Errorf("the operator got %d notices, want one about the run cut off after acting", len(notes))
	}

	// Owned by a request that was never journalled (the crash came between
	// the two): the message is replayed, or nothing would answer it.
	orphan := groupMessage("ev-6")
	if err := rt.ownLoopTrigger("chat-monitor", orphan); err != nil {
		t.Fatal(err)
	}
	rt.setTriggerOwner("chat-monitor", orphan, "ask-never-journalled")
	rt.replayLoopTriggers(context.Background())
	waitUntil(t, "the orphan's replay", func() bool { return len(rec.got()) == 1 })
}

// A run that fails is retried with its message — not as a bare "retry" with
// none — and a run that succeeds closes the triggers that waited before it in
// the same chat, which it read with the thread.
func TestAFailedRunIsRetriedWithItsMessage(t *testing.T) {
	rt := loopRuntime(t)
	rec := &recordingLoop{fail: errors.New("the model was overloaded")}
	l := rec.loop("chat-monitor")
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}

	trig := groupMessage("ev-7")
	if err := rt.ownLoopTrigger(l.Name, trig); err != nil {
		t.Fatal(err)
	}
	rt.runLoopDurable(context.Background(), l, trig, 1)
	if st := triggerStatus(t, rt, l.Name, "ev-7").Status; st != store.LoopTriggerRetry {
		t.Fatalf("after a failed run the trigger is %q, want retry", st)
	}

	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	if !rt.retryLoopTriggers(context.Background(), l) {
		t.Fatal("the retry found no message to retry")
	}
	waitUntil(t, "the retry", func() bool { return len(rec.got()) == 2 })
	if got := rec.got()[1]; got.Payload["content"] != "@karmax make the Northwind deck" {
		t.Errorf("retried with %+v, want the message", got.Payload)
	}
	waitUntil(t, "the trigger to close", func() bool {
		return triggerStatus(t, rt, l.Name, "ev-7").Status == store.LoopTriggerDone
	})
}

// A message too old to act on by the time the daemon is back is not answered
// now.
func TestAStaleEventIsNotReplayed(t *testing.T) {
	before := loopRuntime(t)
	old := groupMessage("ev-8")
	old.Payload[payloadEventAt] = time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339Nano)
	if err := before.ownLoopTrigger("chat-monitor", old); err != nil {
		t.Fatal(err)
	}
	rec := &recordingLoop{}
	rt := restartWith(t, before, rec.loop("chat-monitor"))
	rt.replayLoopTriggers(context.Background())
	time.Sleep(50 * time.Millisecond)
	if len(rec.got()) != 0 {
		t.Error("a three-hour-old message was answered after a restart")
	}
}

// Two spaces write while the loop is busy: both are answered.
func TestTwoSpacesWritingToABusyLoopBothRun(t *testing.T) {
	rt := loopRuntime(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var mu sync.Mutex
	ran := map[string]bool{}
	l := loopkit.Loop{Name: "chat", Run: func(_ context.Context, k loopkit.Kit) error {
		id, _ := k.Trigger().Payload["event_id"].(string)
		if id == "first" {
			started <- struct{}{}
			<-release
		}
		mu.Lock()
		ran[id] = true
		mu.Unlock()
		return nil
	}}
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	deliver := func(id, space string) {
		t.Helper()
		if err := rt.deliverToLoops(context.Background(), []string{l.Name}, sourceEvent(id, "gchat", "me@example.com/"+space, nil)); err != nil {
			t.Fatal(err)
		}
	}
	deliver("first", "spaces/C")
	<-started
	deliver("a", "spaces/A")
	waitUntil(t, "a is queued", func() bool { return triggerStatus(t, rt, l.Name, "a").Status == store.LoopTriggerQueued })
	deliver("b", "spaces/B")
	waitUntil(t, "b is queued", func() bool { return triggerStatus(t, rt, l.Name, "b").Status == store.LoopTriggerQueued })
	close(release)
	waitUntil(t, "both spaces' messages run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return ran["a"] && ran["b"]
	})
	waitUntil(t, "both rows close", func() bool {
		return triggerStatus(t, rt, l.Name, "a").Status == store.LoopTriggerDone && triggerStatus(t, rt, l.Name, "b").Status == store.LoopTriggerDone
	})
}

// Whoever queues a message for a busy loop notes so after the loop could take
// it. That note must not undo the run's own: the message would run again at the
// next start.
func TestALateQueuedNoteDoesNotReopenAMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		begun   int // runs begun when the note is made
		now     string
		attempt int // the run the note is about
		want    string
	}{
		"not begun":                  {0, store.LoopTriggerPending, 1, store.LoopTriggerQueued},
		"begun":                      {1, store.LoopTriggerRunning, 1, store.LoopTriggerRunning},
		"failed":                     {1, store.LoopTriggerRetry, 1, store.LoopTriggerRetry},
		"done":                       {1, store.LoopTriggerDone, 1, store.LoopTriggerDone},
		"its retry waits":            {1, store.LoopTriggerRetry, 2, store.LoopTriggerQueued},
		"its replay waits":           {1, store.LoopTriggerRunning, 2, store.LoopTriggerQueued},
		"answered while retry waits": {1, store.LoopTriggerDone, 2, store.LoopTriggerDone},
	} {
		t.Run(name, func(t *testing.T) {
			rt := loopRuntime(t)
			trig := sourceEvent("1", "gchat", "me@example.com/spaces/A", nil)
			if err := rt.ownLoopTrigger("chat", trig); err != nil {
				t.Fatal(err)
			}
			rt.markTrigger("chat", trig, tc.now, tc.begun > 0)
			rt.noteQueued("chat", trig, tc.attempt)
			if got := triggerStatus(t, rt, "chat", "1").Status; got != tc.want {
				t.Errorf("%s, want %s", got, tc.want)
			}
		})
	}
}

// The run that kept a loop busy may end at any moment while the next message is
// being queued. Whenever it does, the message runs once, soon, and is closed.
func TestAMessageQueuedAsTheLoopEndsRunsOnceAndCloses(t *testing.T) {
	for _, at := range []string{"busy", "queued"} {
		t.Run("ends when "+at, func(t *testing.T) {
			rt := loopRuntime(t)
			release, started := make(chan struct{}), make(chan struct{}, 1)
			var mu sync.Mutex
			ran := map[string]int{}
			l := loopkit.Loop{Name: "chat", Run: func(_ context.Context, k loopkit.Kit) error {
				id, _ := k.Trigger().Payload["event_id"].(string)
				if id == "first" {
					started <- struct{}{}
					<-release
				}
				mu.Lock()
				ran[id]++
				mu.Unlock()
				return nil
			}}
			rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
			free := func() bool {
				got, err := rt.store.AcquireLoopLease(l.Name, "test", time.Minute)
				if err != nil || !got {
					return false
				}
				return rt.store.ReleaseLoopLease(l.Name, "test") == nil
			}
			var once sync.Once
			old := queueStep
			t.Cleanup(func() { queueStep = old })
			queueStep = func(step string) {
				if step != at {
					return
				}
				once.Do(func() {
					close(release)
					waitUntil(t, "the first run ends", free)
					if at == "queued" {
						waitUntil(t, "the second has run", func() bool {
							return triggerStatus(t, rt, l.Name, "second").Status == store.LoopTriggerDone
						})
					}
					time.Sleep(50 * time.Millisecond) // the end of a run empties the queue
				})
			}
			for _, id := range []string{"first", "second"} {
				if err := rt.deliverToLoops(context.Background(), []string{l.Name}, sourceEvent(id, "gchat", "me@example.com/spaces/"+id, nil)); err != nil {
					t.Fatal(err)
				}
				if id == "first" {
					<-started
				}
			}
			waitUntil(t, "both rows close", func() bool {
				return triggerStatus(t, rt, l.Name, "first").Status == store.LoopTriggerDone &&
					triggerStatus(t, rt, l.Name, "second").Status == store.LoopTriggerDone
			})
			time.Sleep(100 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if ran["first"] != 1 || ran["second"] != 1 || triggerStatus(t, rt, l.Name, "second").Status != store.LoopTriggerDone {
				t.Errorf("ran %v, the second is %s", ran, triggerStatus(t, rt, l.Name, "second").Status)
			}
		})
	}
}

func TestFinishingATriggerClosesOnlyItsOwnConversation(t *testing.T) {
	const a, b = "me@example.com/spaces/A", "me@example.com/spaces/B"
	for name, tc := range map[string]struct {
		waiting, finished loopkit.Trigger
		want              string
	}{
		"another space":    {sourceEvent("1", "gchat", a, nil), sourceEvent("2", "gchat", b, nil), store.LoopTriggerPending},
		"the same space":   {sourceEvent("1", "gchat", a, nil), sourceEvent("2", "gchat", a, nil), store.LoopTriggerDone},
		"no conversation":  {sourceEvent("1", "host", "", nil), sourceEvent("2", "host", "", nil), store.LoopTriggerPending},
		"a WhatsApp group": {groupMessage("1"), groupMessage("2"), store.LoopTriggerDone},
	} {
		t.Run(name, func(t *testing.T) {
			rt := loopRuntime(t)
			for _, trig := range []loopkit.Trigger{tc.waiting, tc.finished} {
				if err := rt.ownLoopTrigger("chat", trig); err != nil {
					t.Fatal(err)
				}
			}
			rt.finishTrigger("chat", tc.finished)
			if got := triggerStatus(t, rt, "chat", "1").Status; got != tc.want {
				t.Errorf("the waiting trigger is %s, want %s", got, tc.want)
			}
		})
	}
}

// Rows from before events carried a conversation share the key "kind:event".
func TestRowsWithTheOldSharedKeyDoNotSupersedeEachOther(t *testing.T) {
	rt := loopRuntime(t)
	p := newPendingTriggers()
	for _, id := range []string{"1", "2"} {
		if _, err := rt.store.RecordLoopTrigger(store.LoopTrigger{Loop: "chat", EventID: id, Conversation: "kind:event",
			Kind: loopkit.TriggerEvent, Payload: `{"source":"gchat","account":"me@example.com","data":{"space":"spaces/` + id + `"}}`}); err != nil {
			t.Fatal(err)
		}
		trig, err := triggerFromRow(triggerStatus(t, rt, "chat", id))
		if err != nil {
			t.Fatal(err)
		}
		p.add("chat", queuedRun{Trigger: trig})
	}
	if got := queuedIDs(p.take("chat")); got != "1,2" {
		t.Errorf("replayed rows queued as %q, want both", got)
	}
	last, _ := triggerFromRow(triggerStatus(t, rt, "chat", "2"))
	rt.finishTrigger("chat", last)
	if got := triggerStatus(t, rt, "chat", "1").Status; got != store.LoopTriggerPending {
		t.Errorf("an old row was closed by another's run: %s", got)
	}
}

func TestUnansweredLoopTriggers(t *testing.T) {
	chat := func(space, extra string) string {
		return `{"source":"gchat","account":"me@example.com","data":{"space":"spaces/` + space + `","space_type":"DIRECT_MESSAGE"` + extra + `}}`
	}
	const mention = `,"mentions_me":true,"sender":"users/7"`
	type row struct {
		id, conversation, payload string
		ran                       bool
	}
	for name, tc := range map[string]struct {
		rows []row
		want string
	}{
		"closed by another space's run":    {[]row{{"1", "kind:event", chat("A", ""), false}, {"2", "kind:event", chat("B", ""), true}}, "1"},
		"answered by its own space's run":  {[]row{{"1", "kind:event", chat("A", ""), false}, {"2", "kind:event", chat("A", ""), true}}, ""},
		"an earlier run did not see it":    {[]row{{"1", "kind:event", chat("A", ""), true}, {"2", "kind:event", chat("A", ""), false}}, "2"},
		"a mention lost to chatter":        {[]row{{"1", "kind:event", chat("A", mention), false}, {"2", "kind:event", chat("A", ""), true}}, "1"},
		"chatter before a mention's run":   {[]row{{"1", "kind:event", chat("A", ""), false}, {"2", "kind:event", chat("A", mention), true}}, ""},
		"no conversation is only itself":   {[]row{{"1", "kind:event", `{"source":"host"}`, false}, {"2", "kind:event", `{"source":"host"}`, true}}, "1"},
		"new rows go by their own key":     {[]row{{"1", "conv:x:a|x:me", "{}", false}, {"2", "conv:x:a|x:me", "{}", true}, {"3", "conv:x:b|x:me", "{}", false}}, "3"},
		"an unreadable row does not break": {[]row{{"1", "kind:event", "not json", false}}, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			rt := loopRuntime(t)
			since := time.Now().Add(-time.Minute)
			for _, r := range tc.rows {
				if _, err := rt.store.RecordLoopTrigger(store.LoopTrigger{Loop: "chat", EventID: r.id, Conversation: r.conversation,
					Kind: loopkit.TriggerEvent, Payload: r.payload}); err != nil {
					t.Fatal(err)
				}
				if err := rt.store.SetLoopTriggerStatus(store.LoopTriggerKey("chat", r.id), store.LoopTriggerDone, r.ran); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Millisecond) // distinct created_at
			}
			if _, err := rt.store.RecordLoopTrigger(store.LoopTrigger{Loop: "chat", EventID: "open", Conversation: "event:open", Payload: "{}"}); err != nil {
				t.Fatal(err)
			}
			found, err := UnansweredLoopTriggers(rt.store, since)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, f := range found {
				ids = append(ids, f.EventID)
			}
			if got := strings.Join(ids, ","); got != tc.want {
				t.Errorf("found %q, want %q", got, tc.want)
			}
			if later, _ := UnansweredLoopTriggers(rt.store, time.Now().Add(time.Minute)); len(later) != 0 {
				t.Errorf("%d triggers from before the given time", len(later))
			}
		})
	}
}
