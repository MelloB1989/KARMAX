package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/sources/github"
	"github.com/MelloB1989/karmax/internal/sources/gmail"
	"github.com/MelloB1989/karmax/internal/sources/slack"
)

func sourceEvent(c bus.Conversation) bus.Event {
	return sources.Event{Source: c.Channel, Account: "me@example.com", Key: "k", Conversation: c}.BusEvent("a")
}

// Each channel's events name their conversation the same way, and the agent
// reads it without knowing the channel.
func TestConversationKeyOfEverySource(t *testing.T) {
	dm := gchat.Space{Name: "spaces/DM1", Type: "DIRECT_MESSAGE"}
	room := gchat.Space{Name: "spaces/ROOM", Type: "SPACE"}
	msgIn := func(sp gchat.Space, thread string) gchat.Message {
		return gchat.Message{Name: sp.Name + "/messages/1", Thread: thread}
	}
	comms := bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "111@s.whatsapp.net"}),
		bus.Conversation{Channel: "whatsapp", ID: "wa-main/111@s.whatsapp.net"})
	cases := []struct {
		name string
		evt  bus.Event
		want string
	}{
		{"gchat dm", sourceEvent(gchat.Conversation("Me@Example.com", dm, msgIn(dm, "spaces/DM1/threads/x"), "bob")), "conv:gchat:me@example.com/spaces/DM1"},
		{"gchat space thread", sourceEvent(gchat.Conversation("me@example.com", room, msgIn(room, "spaces/ROOM/threads/T"), "bob")), "conv:gchat:me@example.com/spaces/ROOM/threads/T"},
		{"gmail thread", sourceEvent(gmail.Conversation("me@example.com", "t9", "m1", "dana@example.org")), "conv:gmail:me@example.com/t9"},
		{"github issue", sourceEvent(github.Conversation("Contoso/App", 12, "4001", "alice")), "conv:github:contoso/app#12"},
		{"calendar event", sourceEvent(gcal.Conversation("me@example.com", "ev1", "")), "conv:gcal:me@example.com/ev1"},
		{"slack thread", sourceEvent(slack.Conversation("acme", "C1", "171.1", "U1")), "conv:slack:acme/C1/171.1"},
		{"whatsapp", comms, "conv:whatsapp:wa-main/111@s.whatsapp.net"},
		{"a delegation's result, back to its conversation", bus.NewEvent(bus.EventDelegationDone, "a",
			map[string]any{"origin_session": "agent:a:conv:gmail:me@example.com/t9"}), "conv:gmail:me@example.com/t9"},
		{"a delegation the agent's own session started", bus.NewEvent(bus.EventDelegationDone, "a",
			map[string]any{"origin_session": "agent:a"}), ""},
		{"scheduled job", bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "j"}), ""},
		{"webhook with no conversation", bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "ci"}), ""},
	}
	for _, c := range cases {
		if got := ConversationKeyOf(c.evt); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		// The mailbox orders by the same conversation.
		if c.want != "" && conversationKey(c.evt) != c.want {
			t.Errorf("%s: mailbox lane %q, want the conversation", c.name, conversationKey(c.evt))
		}
	}
}

type keySender struct {
	mu   sync.Mutex
	keys []string
	msgs []string
	turn HarnessTurn
}

func (k *keySender) Send(ctx context.Context, key, _, _ string) (HarnessTurn, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.keys = append(k.keys, key)
	k.msgs = append(k.msgs, HarnessUserMessage(ctx))
	return k.turn, nil
}

// Two chats go to two sessions, the same chat to one, and a turn for no
// conversation to the agent's own; the session is told the message apart
// from its context, for the conversation's recap.
func TestTurnsAreRoutedToTheirConversationsSession(t *testing.T) {
	s := &keySender{turn: HarnessTurn{Available: true, Text: "ok"}}
	b := NewHarnessBrain(s, "agent:a", "agent", &fakeBrain{})
	turn := func(conv, msg string) {
		ctx := WithTurnContext(WithConversationKey(context.Background(), conv), "CONTEXT")
		if _, _, err := b.ProcessMessageWithheld(ctx, msg, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	turn("conv:gchat:x/spaces/A", "hi from A")
	turn("conv:gchat:x/spaces/B", "hi from B")
	turn("conv:gchat:x/spaces/A", "again A")
	turn("", "a scheduled job")
	want := []string{"agent:a:conv:gchat:x/spaces/A", "agent:a:conv:gchat:x/spaces/B", "agent:a:conv:gchat:x/spaces/A", "agent:a"}
	for i, k := range want {
		if s.keys[i] != k {
			t.Fatalf("turn %d went to %q, want %q (all: %q)", i, s.keys[i], k, s.keys)
		}
	}
	if s.msgs[0] != "hi from A" {
		t.Errorf("the session was told the message as %q", s.msgs[0])
	}
	base, conv := SplitConversationSessionKey(want[0])
	if base != "agent:a" || conv != "conv:gchat:x/spaces/A" || ConversationSessionKey(base, conv) != want[0] {
		t.Errorf("split %q %q", base, conv)
	}
}

// Exclusive mode parks a conversation's turn exactly as it parks any other:
// the conversation does not change what an outage does.
func TestAConversationsTurnIsParkedInAnOutage(t *testing.T) {
	fb := &meteredBrain{}
	_, clk, _, b := exclusiveRig(30*time.Minute, fb)
	ctx := WithConversationKey(context.Background(), "conv:gmail:x/t1")
	out, _, err := b.ProcessMessageWithheld(ctx, "hello", nil, nil)
	p, ok := Parked(err)
	if !ok || out != "" || !p.RetryAt.After(clk.now()) || fb.n() != 0 {
		t.Fatalf("want a parked turn and no API call: %q %v (api calls %d)", out, err, fb.n())
	}
}
