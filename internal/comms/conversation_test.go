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

// Every comms channel's inbound message names its conversation in the same
// way, read back from the event log as a subscriber sees it: one per chat,
// per receiving channel; two people are two conversations.
func TestAnInboundMessageNamesItsConversation(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
	mgr := NewManager(b, s, zap.NewNop())
	ch := newFakeChannel("wa-main", "whatsapp")
	if err := mgr.Register(ch, "agent-main"); err != nil {
		t.Fatal(err)
	}
	events := consume(t, b, bus.EventCommsMessage)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	for i, who := range []string{"111@s.whatsapp.net", "222@s.whatsapp.net", "111@s.whatsapp.net"} {
		ch.inbox <- Message{ID: "m" + string(rune('a'+i)), ChannelID: who, ChannelType: "whatsapp",
			SenderID: who, Direction: Inbound, Content: "hi", Timestamp: time.Now()}
	}
	var keys []string
	for range 3 {
		evt := waitForEvent(t, events, bus.EventCommsMessage)
		c, ok := bus.ConversationOf(evt)
		if !ok {
			t.Fatalf("comms.message without a conversation: %+v", evt.Payload)
		}
		keys = append(keys, c.Key())
	}
	if keys[0] != "conv:whatsapp:wa-main/111@s.whatsapp.net" || keys[0] != keys[2] || keys[0] == keys[1] {
		t.Fatalf("conversations %q", keys)
	}
}
