package whatsapp

import (
	"encoding/json"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"go.uber.org/zap"
)

// wacliProvider turns an item into the webhook wacli posts.
type wacliProvider struct{}

func (wacliProvider) NoThreads() string { return "wacli does not say which message a reply quotes" }

func (p wacliProvider) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	w, m, ok := p.route(t, it)
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.Envelope(w, m), true
}

func (p wacliProvider) Message(t *testing.T, it commstest.Item) (comms.Message, bool) {
	t.Helper()
	_, m, ok := p.route(t, it)
	return m, ok
}

// route posts the item as wacli would and returns what reached the inbox.
func (wacliProvider) route(t *testing.T, it commstest.Item) (*WhatsAppChannel, comms.Message, bool) {
	t.Helper()
	w := New(it.Account, "/nonexistent/wacli", "", "", zap.NewNop())
	chat, sender := it.Chat+"@newsletter", it.Sender+"@s.whatsapp.net"
	switch it.Audience {
	case comms.AudienceDM:
		chat = sender
	case comms.AudienceGroup:
		chat = it.Chat + "@g.us"
	}
	event := "incoming_message"
	if it.FromUs {
		event = "outgoing_message"
	}
	body, _ := json.Marshal(map[string]any{"event": event, "payload": map[string]any{
		"chat": map[string]any{"jid": chat, "is_group": it.Audience == comms.AudienceGroup},
		"message": map[string]any{"id": it.ID, "chat_jid": chat, "sender_jid": sender, "content": it.Text,
			"mentions_me": it.Mention},
	}})
	var env wacliWebhookEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatal(err)
	}
	w.routeEvent(env)
	select {
	case m := <-w.inbox:
		return w, m, true
	default:
		return w, comms.Message{}, false
	}
}

func TestWhatsAppConforms(t *testing.T) {
	commstest.Run(t, wacliProvider{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Unsupported("the webhook answers 200 before the message is stored"),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapFullInbox:       comms.Unsupported("a full inbox drops the message after answering 200"),
	}, commstest.NotChecked))
}
