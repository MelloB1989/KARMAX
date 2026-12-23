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

func (wacliProvider) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	w := New(it.Account, "/nonexistent/wacli", "", "", zap.NewNop())
	chat, sender := it.Chat+"@newsletter", it.Sender+"@s.whatsapp.net"
	switch it.Audience {
	case comms.AudienceDM:
		chat = sender
	case comms.AudienceGroup:
		chat = it.Chat + "@g.us"
	}
	body, _ := json.Marshal(map[string]any{"event": "incoming_message", "payload": map[string]any{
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
		return comms.Envelope(w, m), true
	default:
		return comms.InboundMessage{}, false
	}
}

func TestWhatsAppConforms(t *testing.T) {
	commstest.Run(t, wacliProvider{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapDurableAck:      comms.Unsupported("the webhook answers 200 before the message is stored"),
	}, commstest.NotChecked))
}
