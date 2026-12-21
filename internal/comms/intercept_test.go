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

func TestInterceptorConsumesOnlyWhatItClaims(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
	mgr := NewManager(b, s, zap.NewNop())
	ch := newFakeChannel("wa", "whatsapp")
	if err := mgr.Register(ch, "agent-main"); err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 4)
	mgr.SetInterceptor(func(channelID string, msg Message) bool {
		seen <- channelID
		return msg.Content == "approve A7K2"
	})
	events := consume(t, b, bus.EventCommsMessage)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}

	ch.inbox <- Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "approve A7K2", Timestamp: time.Now()}
	ch.inbox <- Message{ID: "m2", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now()}

	if ev := waitForEvent(t, events, bus.EventCommsMessage); ev.Payload["content"] != "hello" {
		t.Fatalf("published %+v, want only the message the interceptor let through", ev.Payload)
	}
	for i := 0; i < 2; i++ {
		if id := <-seen; id != "wa" {
			t.Errorf("interceptor saw channel %q, want wa", id)
		}
	}
	// A consumed message is still stored.
	msgs, err := s.ListChannelMessages("chat-1", 10)
	if err != nil || len(msgs) != 2 {
		t.Errorf("stored %d messages (%v), want both", len(msgs), err)
	}
}

func TestPostThreadFallbackRecordsTheProducerAsked(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	ch := newFakeChannel("wa", "whatsapp")
	if err := mgr.Register(ch, "agent-main"); err != nil {
		t.Fatal(err)
	}
	// Two notices sharing most of their words: a loop post would be refused as
	// a rephrase, a notice is not.
	first := "KARMAX needs your decision A7K2 merge branch fleet agent-01 opsask tonight"
	second := "A7K2 approved by operator via fleet merge branch fleet agent-01 opsask tonight"
	ctx := WithProducer(context.Background(), ProducerNotice)
	for _, text := range []string{first, second} {
		if _, err := mgr.PostThread(ctx, "wa", "chat-1", "", text); err != nil {
			t.Fatalf("PostThread(%q): %v", text, err)
		}
	}
	msgs, _ := s.ListChannelMessages("chat-1", 10)
	if len(msgs) != 2 || msgs[0].SenderID != ProducerNotice {
		t.Fatalf("stored %+v, want both recorded as notices", msgs)
	}
	if _, err := mgr.PostThread(context.Background(), "wa", "chat-1", "", second+" again"); err == nil {
		t.Error("a loop post repeating a notice in other words was sent")
	}
}

// replyingChannel reports each send's id the way wacli answers.
type replyingChannel struct {
	*fakeChannel
	n int
}

func (c *replyingChannel) SendReplying(ctx context.Context, target, content, _ string) ([]byte, error) {
	c.n++
	if err := c.Send(ctx, target, content); err != nil {
		return nil, err
	}
	return []byte(`{"ok":true,"message":{"id":"WAMSG` + string(rune('0'+c.n)) + `"}}`), nil
}

func TestPostThreadIDReturnsTheSentMessageID(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	if err := mgr.Register(&replyingChannel{fakeChannel: newFakeChannel("wa", "whatsapp")}, "agent-main"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(newFakeChannel("plain", "webhook"), "agent-main"); err != nil {
		t.Fatal(err)
	}
	ctx := WithProducer(context.Background(), ProducerNotice)
	if thread, id, err := mgr.PostThreadID(ctx, "wa", "chat-1", "", "KARMAX needs your decision A7K2"); err != nil || thread != "" || id != "WAMSG1" {
		t.Fatalf("wa: thread %q id %q err %v", thread, id, err)
	}
	if _, id, err := mgr.PostThreadID(ctx, "plain", "chat-2", "", "KARMAX needs your decision A7K2"); err != nil || id != "" {
		t.Fatalf("plain: id %q err %v", id, err)
	}
	if msgs, _ := s.ListChannelMessages("chat-1", 10); len(msgs) != 1 {
		t.Errorf("stored %d messages, want the send recorded", len(msgs))
	}
}
