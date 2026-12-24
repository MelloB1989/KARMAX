package comms

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type fakeChannel struct {
	id      string
	typ     string
	inbox   chan Message
	mu      sync.Mutex
	sent    []sentMessage
	sendErr error
	members *Members // the room's roster, when the test gives one
	perChat bool     // ids are unique in a chat only, as Slack's
}

func (f *fakeChannel) ChatScopedIDs() bool { return f.perChat }

// Members is the room's roster, unknown unless the test set one.
func (f *fakeChannel) Members(context.Context, string) (Members, bool, error) {
	if f.members == nil {
		return Members{}, false, nil
	}
	return *f.members, true, nil
}

type sentMessage struct {
	target  string
	content string
}

func newFakeChannel(id, typ string) *fakeChannel {
	return &fakeChannel{
		id:    id,
		typ:   typ,
		inbox: make(chan Message, 10),
	}
}

func (f *fakeChannel) ID() string { return f.id }

func (f *fakeChannel) Type() string { return f.typ }

func (f *fakeChannel) Start(context.Context) error { return nil }

func (f *fakeChannel) Stop() error { return nil }

func (f *fakeChannel) Send(_ context.Context, target string, content string) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMessage{target: target, content: content})
	return nil
}

func (f *fakeChannel) SendEmbed(ctx context.Context, target string, embed Embed) error {
	return f.Send(ctx, target, embed.Description)
}

func (f *fakeChannel) SendFile(context.Context, string, string, []byte) error { return nil }

func (f *fakeChannel) IncomingMessages() <-chan Message { return f.inbox }

func (f *fakeChannel) sentMessages() []sentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]sentMessage, len(f.sent))
	copy(out, f.sent)
	return out
}

func TestManagerRoutesAndPersistsCleanOutbound(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())

	mgr := NewManager(b, s, zap.NewNop())
	ch := newFakeChannel("discord-main", "discord")
	if err := mgr.Register(ch, "agent-main"); err != nil {
		t.Fatalf("Register: %v", err)
	}

	events := consume(t, b, bus.EventCommsMessage, bus.EventCommsSent)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}

	ch.inbox <- Message{
		ID:          "incoming-1",
		ChannelID:   "discord-target",
		ChannelType: "discord",
		SenderID:    "user-1",
		Direction:   Inbound,
		Content:     "hello",
		Timestamp:   time.Now(),
	}

	inbound := waitForEvent(t, events, bus.EventCommsMessage)
	if inbound.Payload["channel_id"] != "discord-target" {
		t.Fatalf("expected inbound target to be captured, got %+v", inbound.Payload)
	}

	if err := mgr.Send("discord-main", "discord-target", "<think>hidden</think>clean reply"); err != nil {
		t.Fatalf("Send: %v", err)
	}

	sent := ch.sentMessages()
	if len(sent) != 1 {
		t.Fatalf("expected one outbound send, got %d", len(sent))
	}
	if sent[0].target != "discord-target" || sent[0].content != "clean reply" {
		t.Fatalf("unexpected outbound message: %+v", sent[0])
	}

	outbound := waitForEvent(t, events, bus.EventCommsSent)
	if outbound.Payload["content"] != "clean reply" {
		t.Fatalf("outbound event should contain sanitized content, got %+v", outbound.Payload)
	}

	messages, err := s.ListChannelMessages("discord-target", 10)
	if err != nil {
		t.Fatalf("ListChannelMessages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("expected inbound and outbound messages persisted, got %d", len(messages))
	}
}

func TestManagerDNDAlertsAlternativeChannel(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())

	mgr := NewManager(b, s, zap.NewNop())
	primary := newFakeChannel("discord-main", "discord")
	alt := newFakeChannel("whatsapp-main", "whatsapp")
	if err := mgr.RegisterWithOptions(primary, "agent-main", ChannelOptions{DND: true}); err != nil {
		t.Fatalf("RegisterWithOptions primary: %v", err)
	}
	if err := mgr.Register(alt, "agent-main"); err != nil {
		t.Fatalf("Register alt: %v", err)
	}
	mgr.SetOperatorChats("whatsapp-main", []string{"15550001111"})

	if err := mgr.Send("discord-main", "discord-target", "needs attention"); err == nil {
		t.Fatal("expected DND primary send to fail")
	}

	if got := len(primary.sentMessages()); got != 0 {
		t.Fatalf("primary DND channel should not receive sends, got %d", got)
	}
	sent := alt.sentMessages()
	if len(sent) != 1 {
		t.Fatalf("expected one alternative alert, got %d", len(sent))
	}
	if sent[0].content == "" {
		t.Fatal("alternative alert content should not be empty")
	}
}

// consume attaches a subscriber that forwards to a channel, so tests can assert
// on what actually reached the log.
func consume(t *testing.T, b *bus.Log, kinds ...bus.EventKind) <-chan bus.Event {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan bus.Event, 8)
	b.Consume(ctx, "test", kinds, func(_ context.Context, e bus.Event) error {
		out <- e
		return nil
	})
	return out
}

func waitForEvent(t *testing.T, ch <-chan bus.Event, kind bus.EventKind) bus.Event {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case evt := <-ch:
			if evt.Kind == kind {
				return evt
			}
		case <-timeout:
			t.Fatal(fmt.Sprintf("timed out waiting for event %s", kind))
		}
	}
}

// The producer of an outbound is persisted, so the agent can tell a loop post
// from its own answer in the same chat.
func TestSendRecordsItsProducer(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
	mgr := NewManager(b, s, zap.NewNop())
	if err := mgr.Register(newFakeChannel("c", "discord"), "agent-main"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := mgr.SendFrom(ProducerLoop, "c", "chat", "loop says one thing"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Send("c", "chat", "agent says another"); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	rows, _ := s.ListChannelMessages("chat", 10)
	for _, r := range rows {
		got[r.Content] = r.SenderID
	}
	if got["loop says one thing"] != ProducerLoop || IsAnswerProducer(got["loop says one thing"]) {
		t.Errorf("loop post recorded as %q", got["loop says one thing"])
	}
	if !IsAnswerProducer(got["agent says another"]) {
		t.Errorf("agent send recorded as %q, must count as an answer", got["agent says another"])
	}
}

// A message can arrive more than once: a webhook retried, a missed one
// redelivered after a restart. Each time it carries the same id, and only the
// first is acted on — in the same run and after a restart alike, since what
// recognises it is the store.
func TestAMessageThatArrivesAgainIsNotActedOnAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "karmax.db")
	msg := Message{ID: "whatsapp:15550003333@s.whatsapp.net/dup-1", ChannelID: "15550003333@s.whatsapp.net",
		ChannelType: "whatsapp", SenderID: "15550003333", Direction: Inbound, Content: "are we on for 5?", Timestamp: time.Now()}

	run := func(arrivals int) int {
		s, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatalf("store.New: %v", err)
		}
		defer s.Close()
		b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
		mgr := NewManager(b, s, zap.NewNop())
		ch := newFakeChannel("whatsapp-main", "whatsapp")
		if err := mgr.Register(ch, "agent-main"); err != nil {
			t.Fatalf("Register: %v", err)
		}
		events := consume(t, b, bus.EventCommsMessage)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		if err := mgr.StartAll(ctx); err != nil {
			t.Fatalf("StartAll: %v", err)
		}
		for i := 0; i < arrivals; i++ {
			ch.inbox <- msg
		}
		heard := 0
		for {
			select {
			case <-events:
				heard++
			case <-time.After(300 * time.Millisecond):
				return heard
			}
		}
	}

	if heard := run(2); heard != 1 {
		t.Errorf("a message that arrived twice was acted on %d times", heard)
	}
	if heard := run(1); heard != 0 {
		t.Errorf("after a restart, a message already handled was acted on again (%d)", heard)
	}
}
