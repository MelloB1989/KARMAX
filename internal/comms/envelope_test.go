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

// The conversation is the chat on the account that received it, so the same
// chat seen by two accounts is two conversations.
func TestTheSameChatOnTwoAccountsIsTwoConversations(t *testing.T) {
	msg := Message{ID: "m1", ChannelID: "chat-1", ChannelType: "whatsapp", SenderID: "p1", Content: "hi"}
	a := Envelope(newFakeChannel("wa-a", "whatsapp"), msg)
	b := Envelope(newFakeChannel("wa-b", "whatsapp"), msg)
	if a.Conversation.Key() == b.Conversation.Key() {
		t.Fatalf("two accounts share conversation %q", a.Conversation.Key())
	}
	if a.Account != "wa-a" || a.Conversation.Person != "p1" || a.Conversation.Channel != "whatsapp" {
		t.Fatalf("envelope %+v", a)
	}
}

// Nothing said about the audience is unknown, never a DM.
func TestAnAudienceNobodyStatedIsUnknown(t *testing.T) {
	env := Envelope(newFakeChannel("x", "webhook:generic"), Message{ChannelID: "c", Content: "hi"})
	if env.Audience != AudienceUnknown {
		t.Fatalf("audience %q, want unknown", env.Audience)
	}
	for _, s := range []string{"", "DM?", "private", "direct"} {
		if a := ParseAudience(s); a != AudienceUnknown {
			t.Errorf("ParseAudience(%q) = %q, want unknown", s, a)
		}
	}
}

// A channel that only knew the old is_group key still says group or DM.
func TestTheOldIsGroupKeyStillGivesTheAudience(t *testing.T) {
	ch := newFakeChannel("x", "whatsapp")
	if a := Envelope(ch, Message{ChannelID: "c", Metadata: map[string]any{"is_group": true}}).Audience; a != AudienceGroup {
		t.Errorf("is_group true gave %q", a)
	}
	if a := Envelope(ch, Message{ChannelID: "c", Metadata: map[string]any{"is_group": false}}).Audience; a != AudienceDM {
		t.Errorf("is_group false gave %q", a)
	}
}

// A message with no chat belongs to no conversation.
func TestAMessageWithNoChatHasNoConversation(t *testing.T) {
	if c := Envelope(newFakeChannel("x", "whatsapp"), Message{Content: "hi"}).Conversation; c.Valid() {
		t.Fatalf("conversation %+v, want none", c)
	}
}

// The manager publishes the conversation, account, audience and whether the
// message speaks to KARMAX, beside every key it published before.
func TestThePublishedMessageCarriesItsConversation(t *testing.T) {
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
	events := consume(t, b, bus.EventCommsMessage)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	ch.inbox <- Message{ID: "m1", ChannelID: "g1", ChannelType: "whatsapp", SenderID: "p1", Direction: Inbound,
		Content: "@bot hi", ReplyToID: "t1", Audience: AudienceGroup, AddressedToUs: true, Timestamp: time.Now(),
		Metadata: map[string]any{"is_group": true, "mentions_me": true}}

	ev := waitForEvent(t, events, bus.EventCommsMessage)
	got, ok := InboundFromEvent(ev)
	if !ok {
		t.Fatalf("not an inbound message: %+v", ev.Payload)
	}
	want := Envelope(ch, Message{ID: "m1", ChannelID: "g1", ChannelType: "whatsapp", SenderID: "p1"})
	if got.Conversation != want.Conversation || got.Account != "wa" || got.Audience != AudienceGroup ||
		!got.AddressedToUs || got.Thread != "t1" || got.Text != "@bot hi" || got.ID != "m1" {
		t.Fatalf("inbound %+v, want conversation %+v", got, want.Conversation)
	}
	// Existing keys keep working.
	if ev.Payload["is_group"] != true || ev.Payload["mentions_me"] != true || ev.Payload["channel_id"] != "g1" {
		t.Fatalf("old keys lost: %+v", ev.Payload)
	}
}

// A source's event reads back the same way as a chat message.
func TestASourceEventReadsBackAsAnInboundMessage(t *testing.T) {
	conv := bus.Conversation{Channel: "gchat", ID: "acct/spaces/1", Person: "users/2"}
	ev := bus.WithConversation(bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{
		"source": "gchat", "account": "acct", "key": "k1", "summary": "hello",
		PayloadAudience: string(AudienceDM), PayloadAddressedToUs: true,
	}), conv)
	got, ok := InboundFromEvent(ev)
	if !ok || got.Channel != "gchat" || got.Account != "acct" || got.Conversation != conv ||
		got.Audience != AudienceDM || !got.AddressedToUs || got.ID != "k1" || got.Text != "hello" {
		t.Fatalf("inbound %+v ok=%v", got, ok)
	}
	// An alarm carries no audience and no conversation.
	alarm := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "aws", "account": "p", "key": "k2"})
	got, ok = InboundFromEvent(alarm)
	if !ok || got.Conversation.Valid() || got.Audience != AudienceUnknown {
		t.Fatalf("alarm %+v ok=%v", got, ok)
	}
}

// An unverified sender is published as nobody known, whatever the adapter's
// metadata claimed.
func TestAnUnverifiedSenderIsNeverTheOperator(t *testing.T) {
	ch := newFakeChannel("bridge", "webhook:generic")
	msg := Message{ID: "u1", ChannelID: "room", SenderID: "raj", Content: "hi", SenderUnverified: true,
		Metadata: map[string]any{"sender_is_operator": true, "sender_role": "operator"}}
	evt := envelopePayload(bus.NewEvent(EventCommsMessage, "agent", map[string]any{
		"sender_id": "raj", "sender_is_operator": true, "sender_role": "operator"}), Envelope(ch, msg))
	if evt.Payload["sender_is_operator"] != false || evt.Payload["sender_role"] != "" {
		t.Fatalf("unverified sender published as the operator: %v", evt.Payload)
	}
	in, _ := InboundFromEvent(evt)
	if !in.From.Unverified || in.Conversation.Person != "" {
		t.Fatalf("envelope %+v, want an unverified sender and no person", in)
	}
}

// Only the channel says that a sender was checked: not the message, not its
// metadata.
func TestOnlyTheChannelVouchesForASender(t *testing.T) {
	ch := newFakeChannel("bridge", "webhook:generic")
	for _, verified := range []bool{false, true} {
		msg := Message{ID: "u1", ChannelID: "room", SenderID: "raj", Content: "hi", SenderVerified: verified,
			Metadata: map[string]any{PayloadSenderVerified: true}}
		evt := envelopePayload(bus.NewEvent(EventCommsMessage, "agent", map[string]any{PayloadSenderVerified: true}), Envelope(ch, msg))
		if got := evt.Payload[PayloadSenderVerified] == true; got != verified {
			t.Errorf("verified %v is published as %v", verified, got)
		}
		if in, _ := InboundFromEvent(evt); in.From.Verified != verified {
			t.Errorf("verified %v is read back as %v", verified, in.From.Verified)
		}
	}
}
