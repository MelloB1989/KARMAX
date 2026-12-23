package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// oneChannel is a chat channel that receives what the test gives it.
type oneChannel struct {
	id    string
	inbox chan comms.Message
}

func (c *oneChannel) ID() string                                             { return c.id }
func (c *oneChannel) Type() string                                           { return "whatsapp" }
func (c *oneChannel) Start(context.Context) error                            { return nil }
func (c *oneChannel) Stop() error                                            { return nil }
func (c *oneChannel) Send(context.Context, string, string) error             { return nil }
func (c *oneChannel) SendEmbed(context.Context, string, comms.Embed) error   { return nil }
func (c *oneChannel) SendFile(context.Context, string, string, []byte) error { return nil }
func (c *oneChannel) IncomingMessages() <-chan comms.Message                 { return c.inbox }

// published is a WhatsApp message as the comms manager really publishes it.
func published(t *testing.T, account, chat string) bus.Event {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	b := bus.NewLog(s, "", zap.NewNop())
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	got := make(chan bus.Event, 1)
	b.Consume(ctx, "test", []bus.EventKind{bus.EventCommsMessage}, func(_ context.Context, e bus.Event) error { got <- e; return nil })
	m := comms.NewManager(b, s, zap.NewNop())
	ch := &oneChannel{id: account, inbox: make(chan comms.Message, 1)}
	if err := m.Register(ch, "a"); err != nil {
		t.Fatal(err)
	}
	if err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	ch.inbox <- comms.Message{ID: "m1", ChannelID: chat, ChannelType: "whatsapp", SenderID: "p", Content: "hi", Direction: comms.Inbound, Timestamp: time.Now()}
	select {
	case e := <-got:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("the message was never published")
	}
	return bus.Event{}
}

// A WhatsApp message keeps its lane as the manager publishes it: one per
// chat, and one per account that sees the chat.
func TestAWhatsAppMessageHasItsChatsLane(t *testing.T) {
	a1, a2 := laneKey(published(t, "wa-a", "chat-1")), laneKey(published(t, "wa-b", "chat-1"))
	same, other := laneKey(published(t, "wa-a", "chat-1")), laneKey(published(t, "wa-a", "chat-2"))
	if !strings.HasPrefix(a1, "conv:whatsapp:") {
		t.Fatalf("lane %q is not its conversation's", a1)
	}
	if a1 != same || a1 == a2 || a1 == other {
		t.Fatalf("lanes %q %q %q %q", a1, same, a2, other)
	}
}

func alarm(name string, clears bool) bus.Event {
	return sources.Event{Source: "aws", Account: "acct", Key: name, Title: name + " is in ALARM", Condition: "alarm/" + name,
		Clears: clears, Urgent: !clears, At: time.Now()}.BusEvent("a")
}

func TestWhatHasNoConversationWaitsWithItsConditionItsTaskOrAlone(t *testing.T) {
	if laneKey(alarm("cpu", false)) != laneKey(alarm("cpu", true)) || laneKey(alarm("cpu", false)) == laneKey(alarm("disk", false)) {
		t.Error("an alarm's lane is its condition")
	}
	fleet := func(task string) bus.Event {
		return bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "/hooks/x", "body": `{"event":"done","task":"` + task + `"}`})
	}
	if laneKey(fleet("t1")) != laneKey(fleet("t1")) || laneKey(fleet("t1")) == laneKey(fleet("t2")) {
		t.Error("a task's news shares the task's lane")
	}
	job := func() bus.Event {
		return bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "j"})
	}
	if laneKey(job()) == laneKey(job()) {
		t.Error("an event about nothing shared waits alone")
	}
}

func TestOnlyConditionsBeginningOnOneAccountAreAStorm(t *testing.T) {
	if k := stormKey(alarm("cpu", false)); k == "" || k != stormKey(alarm("disk", false)) {
		t.Errorf("two alarms on one account: %q", k)
	}
	if k := stormKey(alarm("cpu", true)); k != "" {
		t.Errorf("an alarm clearing is no storm: %q", k)
	}
	if k := stormKey(chatEvent("c", 1)); k != "" {
		t.Errorf("a message is no storm: %q", k)
	}
}

// An event with no chat id is nobody's message, however isFromOperator
// treats an unknown chat.
func TestAnAlarmIsNeverTheOperators(t *testing.T) {
	a := &Agent{}
	if a.isOperatorMessage(alarm("cpu", false)) || a.isOperatorMessage(bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{})) {
		t.Error("counted as the operator's")
	}
	a.SetOperatorChats([]string{"op"})
	if !a.isOperatorMessage(chatEvent("op", 1)) || a.isOperatorMessage(chatEvent("someone", 1)) {
		t.Error("the operator is known by their chat")
	}
}
