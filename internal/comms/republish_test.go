package comms

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// startRepublishing runs a manager over a fresh store, with a message already
// stored as if the process had died before publishing it.
func startRepublishing(t *testing.T, durable, pending bool) (*fakeChannel, *store.Store) {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: "m1", ChannelID: "chat-1", ChannelType: "whatsapp",
		Direction: string(Inbound), Content: "hello", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if pending {
		if err := s.KVSet(pendingGroup, InboundEventID("wa", "m1"), "1", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	mgr.durableAck = durable
	ch := newFakeChannel("wa", "whatsapp")
	if err := mgr.Register(ch, "agent-main"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	return ch, s
}

func inboundEvents(t *testing.T, s *store.Store) int {
	t.Helper()
	evs, err := s.RecentLogEvents(store.DefaultWorkspace, string(EventCommsMessage), 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// A message stored but never published (still marked pending) is published
// when it is delivered again, and a second redelivery adds no second event.
func TestAStoredButUnpublishedMessageIsPublishedAgain(t *testing.T) {
	ch, s := startRepublishing(t, true, true)
	for i := 0; i < 2; i++ {
		ch.inbox <- Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now().Add(-time.Minute)}
	}
	deadline := time.Now().Add(5 * time.Second)
	for inboundEvents(t, s) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := inboundEvents(t, s); n != 1 {
		t.Fatalf("%d events for one message, want 1", n)
	}
	evs, _ := s.RecentLogEvents(store.DefaultWorkspace, string(EventCommsMessage), 1)
	if evs[0].ID != InboundEventID("wa", "m1") {
		t.Fatalf("event id %q, want the message's own", evs[0].ID)
	}
}

// With the switch off, a redelivery is ignored as before.
func TestWithoutDurableAckARedeliveryIsIgnored(t *testing.T) {
	ch, s := startRepublishing(t, false, false)
	ch.inbox <- Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now().Add(-time.Minute)}
	time.Sleep(300 * time.Millisecond)
	if n := inboundEvents(t, s); n != 0 {
		t.Fatalf("%d events, want none", n)
	}
}

// A message stored and published before the switch was turned on has no
// pending mark and a random event id: redelivered, it must not run again.
func TestAMessageFromBeforeTheSwitchDoesNotRunTwice(t *testing.T) {
	ch, s := startRepublishing(t, true, false)
	acked := make(chan error, 1)
	ch.inbox <- Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now().Add(-time.Minute),
		Done: func(err error) { acked <- err }}
	select {
	case err := <-acked:
		if err != nil {
			t.Fatalf("redelivery not acknowledged: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("redelivery never acknowledged")
	}
	if n := inboundEvents(t, s); n != 0 {
		t.Fatalf("%d events, want none", n)
	}
	if _, found, _ := s.KVGet(pendingGroup, InboundEventID("wa", "m1")); found {
		t.Fatal("a pending mark was left for a message already published")
	}
}
