package webhookchat

import (
	"encoding/json"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"go.uber.org/zap"
)

// fakeChatApp turns an item into the event a Google Chat app receives.
type fakeChatApp struct{}

func (fakeChatApp) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	ch := New(it.Account, map[string]string{"preset": "googlechat"}, zap.NewNop())
	space := map[string]any{"name": "spaces/" + it.Chat}
	switch it.Audience {
	case comms.AudienceDM:
		space["spaceType"] = "DIRECT_MESSAGE"
	case comms.AudienceGroup:
		space["spaceType"] = "SPACE"
	}
	msg := map[string]any{"name": "spaces/" + it.Chat + "/messages/" + it.ID, "text": it.Text, "space": space,
		"sender": map[string]any{"name": "users/" + it.Sender, "type": "HUMAN"}}
	if it.Mention {
		msg["argumentText"] = it.Text
	}
	if it.Thread != "" {
		msg["thread"] = map[string]any{"name": "spaces/" + it.Chat + "/threads/" + it.Thread}
	}
	raw, _ := json.Marshal(map[string]any{"type": "MESSAGE", "message": msg})
	m, ok, _ := ch.parse(raw, "application/json")
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.Envelope(ch, m), true
}

func TestWebhookChatConforms(t *testing.T) {
	commstest.Run(t, fakeChatApp{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapAttachments:     comms.Unsupported("sending a file posts a notice and reports success"),
	}, commstest.NotChecked))
}
