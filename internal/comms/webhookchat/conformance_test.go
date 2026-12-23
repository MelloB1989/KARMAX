package webhookchat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"go.uber.org/zap"
)

// fakeChatApp turns an item into the event a Google Chat app receives.
type fakeChatApp struct{ full *Channel }

func (p *fakeChatApp) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	ch, m, ok := p.parse(t, it)
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.Envelope(ch, m), true
}

func (p *fakeChatApp) Message(t *testing.T, it commstest.Item) (comms.Message, bool) {
	t.Helper()
	_, m, ok := p.parse(t, it)
	return m, ok
}

// parse reads the item as the app event Google Chat posts.
func (*fakeChatApp) parse(t *testing.T, it commstest.Item) (*Channel, comms.Message, bool) {
	t.Helper()
	ch := New(it.Account, map[string]string{"preset": "googlechat"}, zap.NewNop())
	raw := chatEvent(it)
	m, ok, _ := ch.parse(raw, "application/json")
	return ch, m, ok
}

func senderType(it commstest.Item) string {
	if it.FromUs {
		return "BOT"
	}
	return "HUMAN"
}

func TestWebhookChatConforms(t *testing.T) {
	commstest.Run(t, &fakeChatApp{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapAttachments:     comms.Unsupported("sending a file posts a notice and reports success"),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Unsupported("the handler answers once the message is queued, before it is stored"),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapFullInbox:       comms.Supported(),
	}, commstest.NotChecked))
}

func (p *fakeChatApp) Fill(t *testing.T) func() {
	p.full = New("acct-a", map[string]string{"preset": "googlechat", "inbound_token": "tok"}, zap.NewNop())
	for len(p.full.in) < cap(p.full.in) {
		p.full.in <- comms.Message{ID: "filler"}
	}
	return func() {
		for len(p.full.in) > 0 {
			<-p.full.in
		}
	}
}

// Offer posts the item to the channel's inbound address; accepted is a 200.
func (p *fakeChatApp) Offer(t *testing.T, it commstest.Item) (bool, comms.Message) {
	rec := httptest.NewRecorder()
	p.full.HandleInbound(rec, httptest.NewRequest(http.MethodPost, "/comms/acct-a?token=tok", bytes.NewReader(chatEvent(it))))
	if rec.Code != http.StatusOK {
		return false, comms.Message{}
	}
	return true, <-p.full.in
}

// chatEvent is the app event Google Chat posts for the item.
func chatEvent(it commstest.Item) []byte {
	space := map[string]any{"name": "spaces/" + it.Chat}
	switch it.Audience {
	case comms.AudienceDM:
		space["spaceType"] = "DIRECT_MESSAGE"
	case comms.AudienceGroup:
		space["spaceType"] = "SPACE"
	}
	msg := map[string]any{"name": "spaces/" + it.Chat + "/messages/" + it.ID, "text": it.Text, "space": space,
		"sender": map[string]any{"name": "users/" + it.Sender, "type": senderType(it)}}
	if it.Mention {
		msg["argumentText"] = it.Text
	}
	if it.Thread != "" {
		msg["thread"] = map[string]any{"name": "spaces/" + it.Chat + "/threads/" + it.Thread}
	}
	raw, _ := json.Marshal(map[string]any{"type": "MESSAGE", "message": msg})
	return raw
}
