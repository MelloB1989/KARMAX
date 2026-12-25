package runtime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

func reviewMessage(chat, text string) bus.Event {
	return bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": chat, "karmax_channel_id": "wa",
		"channel_type": "whatsapp", "content": text})
}

func reviewUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never: " + what)
}

// reviewAgentRuns starts the agent the review's messages are for.
func reviewAgentRuns(t *testing.T, rt *KarmaxRuntime) {
	t.Helper()
	a, ok := rt.agents.Get("a")
	if !ok {
		t.Fatal("no agent")
	}
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Stop() })
}

func (rt *KarmaxRuntime) reviewRouted(name string) int64 {
	n, _, _ := rt.store.ConsumerOffset(name, "default")
	return n
}

// A provider delivers a message again after the router is done with it. The log
// keeps one row, so no subscriber sees it twice, and nobody ends its
// announcement.
func TestReviewAMessagePublishedAgainAfterItsTurnIsNotAnnouncedForEver(t *testing.T) {
	rt := arrivalsRuntime(t, "on", "1")
	reviewAgentRuns(t, rt) // else the router is done only once it gives up, after its retries
	rt.startAgentRouter(t.Context())
	e := reviewMessage("op", "hello")
	if err := rt.bus.Publish(e); err != nil {
		t.Fatal(err)
	}
	reviewUntil(t, "routed", func() bool { return rt.reviewRouted(bus.SubAgentRouter) > 0 })
	reviewUntil(t, "first announcement ended", func() bool { return rt.announced() == 0 })
	if err := rt.bus.Publish(e); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // longer than the subscriber's idle poll
	if n := rt.announced(); n != 0 {
		t.Fatalf("%d announced for ever", n)
	}
}

// Publish wakes the subscribers before it tells of the event, so the router
// may be done with an event before it is announced.
func TestReviewAnAnnouncementAfterTheRouterIsDoneIsNotLeftBehind(t *testing.T) {
	rt := arrivalsRuntime(t, "on", "1")
	reviewAgentRuns(t, rt) // else the router is done only once it gives up, after its retries
	rt.startAgentRouter(t.Context())
	rt.bus.OnPublish(func(e bus.Event) { // a publisher descheduled between the two
		reviewUntil(t, "routed", func() bool { return rt.reviewRouted(bus.SubAgentRouter) > 0 })
		rt.announce(e)
	})
	if err := rt.bus.Publish(reviewMessage("op", "hello")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := rt.announced(); n != 0 {
		t.Fatalf("%d announced for ever", n)
	}
}

// The same without help: how often it happens by itself.
func TestReviewAnnouncementsLeftBehindUnderLoad(t *testing.T) {
	rt := arrivalsRuntime(t, "on", "1")
	rt.startAgentRouter(t.Context())
	const people, each = 8, 40
	done := make(chan error, people)
	for p := range people {
		go func() {
			for i := range each {
				e := reviewMessage(fmt.Sprint("chat", p), fmt.Sprint(i))
				// Its turn is open already: the agent of this test does not run.
				if _, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + e.ID, AgentID: "a", EventID: e.ID,
					EventKind: string(e.Kind), EventJSON: "{}", Attempt: 1}); err != nil {
					done <- err
					return
				}
				if err := rt.bus.Publish(e); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	for range people {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	reviewUntil(t, "all routed", func() bool { return rt.reviewRouted(bus.SubAgentRouter) >= people*each })
	time.Sleep(200 * time.Millisecond)
	if n := rt.announced(); n != 0 {
		t.Fatalf("%d of %d announced for ever", n, people*each)
	}
}

// Three messages were recorded and the process ended before the router reached
// them. The next process places the first; the others are not announced.
func TestReviewMessagesLeftInTheLogAreAnnouncedAfterARestart(t *testing.T) {
	rt := arrivalsRuntime(t, "on", "1")
	if err := rt.store.SetConsumerOffset(bus.SubAgentRouter, "default", 0); err != nil {
		t.Fatal(err)
	}
	rt.bus.OnPublish(nil) // the process before
	for _, text := range []string{"one", "two", "three"} {
		if err := rt.bus.Publish(reviewMessage("friend", text)); err != nil {
			t.Fatal(err)
		}
	}
	placing, goOn := make(chan struct{}, 3), make(chan struct{})
	rt.work.place = func(context.Context, bus.Event) (string, bool) {
		placing <- struct{}{}
		<-goOn
		return "", false
	}
	defer close(goOn)
	rt.startAgentRouter(t.Context())
	select {
	case <-placing:
	case <-time.After(10 * time.Second):
		t.Fatal("the router never placed the first")
	}
	if n := rt.announced(); n != 2 {
		t.Fatalf("while the first is placed %d of the 2 behind it are announced", n)
	}
}
