package comms

import (
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Payload keys the shared envelope travels in, on a comms.message and on a
// source's webhook.fired alike. The conversation travels in
// bus.PayloadConversation.
const (
	PayloadAccount       = "account"
	PayloadAudience      = "audience"
	PayloadAddressedToUs = "addressed_to_us"
	PayloadThread        = "thread"
	PayloadInThread      = "in_thread" // the thread is one of the channel's own, not a quoted message
	// PayloadForwarded is a bool, there only when the channel says it.
	PayloadForwarded = "forwarded"
	// PayloadSenderUnverified is set when nothing vouches for the sender.
	PayloadSenderUnverified = "sender_unverified"
	// PayloadSenderVerified is set when the channel checked a secret or a
	// signature. Neither key means that nobody said.
	PayloadSenderVerified = bus.PayloadSenderVerified
	// PayloadRevision and PayloadRevisionOf mark an edit or a deletion and
	// name the original message; absent on a new message.
	PayloadRevision   = "revision"
	PayloadRevisionOf = "revision_of"
)

func revisionOf(msg Message) Revision {
	if msg.Revision.Kind == "" {
		return Revision{Kind: RevisionNew}
	}
	return msg.Revision
}

// Envelope is a channel's message in the shared shape. The conversation is
// the chat it arrived in, on the KARMAX channel (account) that received it, so
// one chat seen by two accounts is two conversations.
func Envelope(ch Channel, msg Message) InboundMessage {
	kind := strings.TrimSpace(msg.ChannelType)
	if kind == "" {
		kind = ch.Type()
	}
	var conv bus.Conversation
	if chat := strings.TrimSpace(msg.ChannelID); chat != "" {
		conv = bus.Conversation{Channel: kind, ID: ch.ID() + "/" + chat, Person: msg.SenderID}
	}
	thread := msg.ThreadID
	if thread == "" {
		thread = msg.ReplyToID
	}
	return InboundMessage{
		ID:            msg.ID,
		Channel:       kind,
		Account:       ch.ID(),
		Conversation:  conv,
		Thread:        thread,
		InThread:      msg.ThreadID != "",
		From:          Sender{ID: msg.SenderID, Handle: msg.SenderName, Unverified: msg.SenderUnverified, Verified: msg.SenderVerified},
		Audience:      audienceOf(msg),
		AddressedToUs: msg.AddressedToUs,
		Text:          msg.Content,
		Attachments:   msg.Attachments,
		Revision:      revisionOf(msg),
		At:            msg.Timestamp,
	}
}

// audienceOf is the adapter's audience; a channel that set only the old
// is_group key still says group or DM; a channel that said neither is unknown.
func audienceOf(msg Message) Audience {
	if msg.Audience != "" {
		return ParseAudience(string(msg.Audience))
	}
	if g, ok := msg.Metadata["is_group"].(bool); ok {
		if g {
			return AudienceGroup
		}
		return AudienceDM
	}
	return AudienceUnknown
}

// envelopePayload adds the envelope's keys to a payload and returns the
// event carrying its conversation.
func envelopePayload(evt bus.Event, in InboundMessage) bus.Event {
	evt.Payload[PayloadAccount] = in.Account
	evt.Payload[PayloadAudience] = string(in.Audience)
	evt.Payload[PayloadAddressedToUs] = in.AddressedToUs
	evt.Payload[PayloadThread] = in.Thread
	if in.InThread {
		evt.Payload[PayloadInThread] = true
	}
	if in.Revision.Kind != "" && in.Revision.Kind != RevisionNew {
		evt.Payload[PayloadRevision] = string(in.Revision.Kind)
		evt.Payload[PayloadRevisionOf] = in.Revision.Of
	}
	delete(evt.Payload, PayloadSenderVerified) // only the channel says so, never the message
	if in.From.Verified && !in.From.Unverified {
		evt.Payload[PayloadSenderVerified] = true
	}
	if in.From.Unverified {
		// Whatever the adapter's metadata claimed, an unverified sender is
		// nobody known: not the operator, no role, no person.
		evt.Payload[PayloadSenderUnverified] = true
		evt.Payload["sender_is_operator"] = false
		evt.Payload["sender_role"] = ""
		in.Conversation.Person = ""
	}
	return bus.WithConversation(evt, in.Conversation)
}

// InboundFromEvent reads the shared envelope back from a published event: a
// chat channel's comms.message or a source's webhook.fired. ok is false for
// any other kind.
func InboundFromEvent(evt bus.Event) (InboundMessage, bool) {
	p := evt.Payload
	str := func(k string) string { v, _ := p[k].(string); return v }
	conv, _ := bus.ConversationOf(evt)
	addressed, _ := p[PayloadAddressedToUs].(bool)
	in := InboundMessage{
		Account:       str(PayloadAccount),
		Conversation:  conv,
		Thread:        str(PayloadThread),
		InThread:      p[PayloadInThread] == true,
		Audience:      ParseAudience(str(PayloadAudience)),
		AddressedToUs: addressed,
		Revision:      Revision{Kind: RevisionNew},
		At:            evt.Timestamp,
	}
	switch evt.Kind {
	case EventCommsMessage:
		in.ID = str("message_id")
		in.Channel = str("channel_type")
		if in.Account == "" {
			in.Account = str("karmax_channel_id")
		}
		unverified, _ := p[PayloadSenderUnverified].(bool)
		in.From = Sender{ID: str("sender_id"), Handle: str("sender_name"), Unverified: unverified,
			Verified: !unverified && p[PayloadSenderVerified] == true}
		in.Text = str("content")
		switch ts := p["timestamp"].(type) {
		case time.Time:
			in.At = ts
		case string:
			if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				in.At = t
			}
		}
	case bus.EventWebhookFired:
		in.ID = str("key")
		in.Channel = str("source")
		in.From = Sender{ID: conv.Person}
		in.Text = str("summary")
		if in.Account == "" {
			in.Account = evt.Meta["account"]
		}
	default:
		return InboundMessage{}, false
	}
	if k := str(PayloadRevision); k != "" {
		in.Revision = Revision{Kind: RevisionKind(k), Of: str(PayloadRevisionOf)}
	}
	return in, true
}
