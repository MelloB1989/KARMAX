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
func startRepublishing(t *testing.T, durable bool) (*fakeChannel, *store.Store) {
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

// A message stored but never published is published when it is delivered
// again, and a second redelivery adds no second event.
func TestAStoredButUnpublishedMessageIsPublishedAgain(t *testing.T) {
	ch, s := startRepublishing(t, true)
	for i := 0; i < 2; i++ {
		ch.inbox <- Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now()}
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
	ch, s := startRepublishing(t, false)
	ch.inbox <- Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now()}
	time.Sleep(300 * time.Millisecond)
	if n := inboundEvents(t, s); n != 0 {
		t.Fatalf("%d events, want none", n)
	}
}
