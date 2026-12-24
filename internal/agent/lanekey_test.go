package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/sources/github"
	"github.com/MelloB1989/karmax/internal/sources/gmail"
	"github.com/MelloB1989/karmax/internal/sources/slack"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// oneChannel is a chat channel that receives what the test gives it.
type oneChannel struct {
	id    string
	kind  string
	inbox chan comms.Message
}

func (c *oneChannel) ID() string                                             { return c.id }
func (c *oneChannel) Type() string                                           { return c.kind }
func (c *oneChannel) Start(context.Context) error                            { return nil }
func (c *oneChannel) Stop() error                                            { return nil }
func (c *oneChannel) Send(context.Context, string, string) error             { return nil }
func (c *oneChannel) SendEmbed(context.Context, string, comms.Embed) error   { return nil }
func (c *oneChannel) SendFile(context.Context, string, string, []byte) error { return nil }
func (c *oneChannel) IncomingMessages() <-chan comms.Message                 { return c.inbox }

// published is a chat message as the comms manager really publishes it.
func published(t *testing.T, kind, account, chat string) bus.Event {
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
	ch := &oneChannel{id: account, kind: kind, inbox: make(chan comms.Message, 1)}
	if err := m.Register(ch, "a"); err != nil {
		t.Fatal(err)
	}
	if err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	ch.inbox <- comms.Message{ID: "m1", ChannelID: chat, ChannelType: kind, SenderID: "p", Content: "hi", Direction: comms.Inbound, Timestamp: time.Now()}
	select {
	case e := <-got:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("the message was never published")
	}
	return bus.Event{}
}

// Every channel family: two messages in one chat share a lane, two chats do
// not, and neither does one chat seen from two accounts.
func TestEachChannelsChatIsALane(t *testing.T) {
	source := func(name string, conv func(account, chat string) bus.Conversation) func(*testing.T, string, string) bus.Event {
		n := 0
		return func(_ *testing.T, account, chat string) bus.Event {
			n++
			return sources.Event{Source: name, Account: account, Key: fmt.Sprint(n), Title: "news", Conversation: conv(account, chat), At: time.Now()}.BusEvent("a")
		}
	}
	chat := func(kind string) func(*testing.T, string, string) bus.Event {
		return func(t *testing.T, account, id string) bus.Event { return published(t, kind, account, id) }
	}
	for name, make := range map[string]func(t *testing.T, account, chat string) bus.Event{
		"whatsapp":     chat("whatsapp"),
		"slack app":    chat("slack"),
		"webhook chat": chat("webhook"),
		"gmail":        source("gmail", func(account, id string) bus.Conversation { return gmail.Conversation(account, id, "", "p") }),
		"gchat": source("gchat", func(account, id string) bus.Conversation {
			return gchat.Conversation(account, gchat.Space{Name: "spaces/" + id}, gchat.Message{}, "p")
		}),
		"slack":  source("slack", func(account, id string) bus.Conversation { return slack.Conversation(account, id, "", "p") }),
		"gcal":   source("gcal", func(account, id string) bus.Conversation { return gcal.Conversation(account, id, "p") }),
		"github": source("github", func(_, id string) bus.Conversation { return github.Conversation("org/repo", 0, id, "p") }),
	} {
		t.Run(name, func(t *testing.T) {
			one, two := make(t, "me", "chat-1"), make(t, "me", "chat-1")
			if !strings.HasPrefix(laneKey(one), "conv:") {
				t.Fatalf("lane %q is not its conversation's", laneKey(one))
			}
			if laneKey(one) != laneKey(two) {
				t.Errorf("one chat, two lanes: %q %q", laneKey(one), laneKey(two))
			}
			if other := laneKey(make(t, "me", "chat-2")); other == laneKey(one) {
				t.Errorf("two chats, one lane: %q", other)
			}
			if other := laneKey(make(t, "them", "chat-1")); other == laneKey(one) {
				t.Errorf("two accounts, one lane: %q", other)
			}
		})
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
	other := func() bus.Event {
		return bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "/hooks/y", "body": "ping"})
	}
	if laneKey(other()) == laneKey(other()) {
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
