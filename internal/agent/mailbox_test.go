package agent

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func chatEvent(chat string, n int) bus.Event {
	return bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": chat, "channel_type": "whatsapp", "n": n})
}

// The bug: one slow event made the agent deaf to every other chat.
func TestASlowChatDoesNotBlockAnother(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	release := make(chan struct{})
	fast := make(chan struct{}, 1)
	m := newMailboxes(ctx, zap.NewNop(), func(e bus.Event) {
		if e.Payload["channel_id"] == "slow" {
			<-release
			return
		}
		fast <- struct{}{}
	})

	m.deliver(chatEvent("slow", 1))
	// Give the slow worker a moment to actually be in the handler.
	time.Sleep(50 * time.Millisecond)
	m.deliver(chatEvent("other", 1))

	select {
	case <-fast:
	case <-time.After(3 * time.Second):
		t.Fatal("a stuck conversation blocked an unrelated one")
	}
	close(release)
}

func TestOneChatStaysInOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const n = 50
	var (
		mu   sync.Mutex
		seen []int
	)
	done := make(chan struct{})
	m := newMailboxes(ctx, zap.NewNop(), func(e bus.Event) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, e.Payload["n"].(int))
		if len(seen) == n {
			close(done)
		}
	})

	// Retried on backpressure, as the event log's consumer does — the ordering
	// claim is about what a chat sees, not about the queue never filling.
	for i := 0; i < n; i++ {
		m.deliver(chatEvent("one", i))
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not everything arrived")
	}

	mu.Lock()
	defer mu.Unlock()
	for i, v := range seen {
		if v != i {
			t.Fatalf("message %d was handled at position %d — a chat was reordered", v, i)
		}
	}
}

// More chats at once than may be at work: the rest wait for a place, and each
// gets its turn.
func TestAChatBeyondThoseAtWorkWaitsForAPlace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const chats = maxConversations + 10
	block := make(chan struct{})
	in := make(chan struct{}, chats)
	m := newMailboxes(ctx, zap.NewNop(), func(bus.Event) { in <- struct{}{}; <-block })
	for i := range chats {
		m.deliver(chatEvent(fmt.Sprint("chat", i), 0))
	}
	turns := func(n int) {
		t.Helper()
		for i := range n {
			select {
			case <-in:
			case <-time.After(5 * time.Second):
				t.Fatalf("%d of %d turns began", i, n)
			}
		}
	}
	turns(maxConversations)
	select {
	case <-in:
		t.Errorf("more than %d chats are at work at once", maxConversations)
	case <-time.After(100 * time.Millisecond):
	}
	close(block)
	turns(chats - maxConversations)
}

// A long queue is said in the log once, not for every message in it, and again
// only for a new one after it went down.
func TestALongQueueIsSaidInTheLogOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	core, logs := observer.New(zap.WarnLevel)
	step := make(chan struct{})
	m := newMailboxes(ctx, zap.New(core), func(bus.Event) { <-step })
	said := func(when string, want int) {
		t.Helper()
		if got := logs.FilterMessageSnippet("many messages wait").Len(); got != want {
			t.Errorf("%s: said %d times, want %d", when, got, want)
		}
	}
	send := func(n int) {
		for i := range n {
			m.deliver(chatEvent(fmt.Sprint("chat", i%3), i))
		}
	}
	send(manyWait) // some of these are at work, so not more than manyWait wait
	said("at the bound", 0)
	send(100)
	said("beyond it", 1)
	for range manyWait + 100 {
		step <- struct{}{}
	}
	send(manyWait + 100)
	said("a second time", 2)
}

func TestConversationsAreKeyedByWhatMustStayOrdered(t *testing.T) {
	cases := []struct {
		name string
		evt  bus.Event
		want string
	}{
		{"a chat", chatEvent("wa-123", 0), "chat:wa-123"},
		{"a scheduled job", bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "j1"}), "job:j1"},
		{"a webhook route", bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "/hook"}), "hook:/hook"},
		{"a timer", bus.NewEvent(bus.EventTimerFired, "a", map[string]any{"timer_id": "t1"}), "timer:t1"},
		{"anything else", bus.NewEvent(bus.EventDelegationDone, "a", nil), "kind:delegation.completed"},
		{"a chat with no id", bus.NewEvent(bus.EventCommsMessage, "a", nil), "kind:comms.message"},
	}
	for _, tc := range cases {
		if got := conversationKey(tc.evt); got != tc.want {
			t.Errorf("%s: key = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAQuietConversationRetiresItsWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	handled := make(chan struct{})
	m := newMailboxes(ctx, zap.NewNop(), func(bus.Event) { close(handled) })
	m.deliver(chatEvent("one", 0))
	<-handled // what is unread at the end stays, for the next run
	if m.active() != 1 {
		t.Fatalf("active = %d, want 1", m.active())
	}

	// Cancelling is the other way a worker goes away, and it must not leak.
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.active() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("%d workers survived cancellation", m.active())
}
