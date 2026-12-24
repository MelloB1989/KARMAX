package whatsapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"go.uber.org/zap"
)

// wacliProvider turns an item into the webhook wacli posts. full is the
// channel whose inbox the full-inbox check fills.
type wacliProvider struct{ full *WhatsAppChannel }

func (*wacliProvider) NoThreads() string { return "wacli does not say which message a reply quotes" }

func (p *wacliProvider) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	w, m, ok := p.route(t, it)
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.Envelope(w, m), true
}

func (p *wacliProvider) Message(t *testing.T, it commstest.Item) (comms.Message, bool) {
	t.Helper()
	_, m, ok := p.route(t, it)
	return m, ok
}

// webhookBody is what wacli posts for the item.
func webhookBody(it commstest.Item) []byte {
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
			"mentions_me": it.Mention, "quoted_is_from_me": it.ReplyToUs, "message_type": messageType(it), "file_name": it.File},
	}})
	return body
}

// route posts the item as wacli would and returns what reached the inbox.
func (*wacliProvider) route(t *testing.T, it commstest.Item) (*WhatsAppChannel, comms.Message, bool) {
	t.Helper()
	w := New(it.Account, "/nonexistent/wacli", "", "", zap.NewNop())
	var env wacliWebhookEnvelope
	if err := json.Unmarshal(webhookBody(it), &env); err != nil {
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

func (p *wacliProvider) Fill(t *testing.T) func() {
	p.full = New("acct-a", "/nonexistent/wacli", "", "", zap.NewNop())
	for len(p.full.inbox) < cap(p.full.inbox) {
		p.full.inbox <- comms.Message{ID: "filler"}
	}
	return func() {
		for len(p.full.inbox) > 0 {
			<-p.full.inbox
		}
	}
}

// Offer posts the item to the webhook; accepted is a 200, given once the
// message is handled.
func (p *wacliProvider) Offer(t *testing.T, it commstest.Item) (bool, comms.Message) {
	post := func() int {
		rec := httptest.NewRecorder()
		p.full.HandleWebhook(rec, httptest.NewRequest(http.MethodPost, "/wacli", bytes.NewReader(webhookBody(it))))
		return rec.Code
	}
	if len(p.full.inbox) == cap(p.full.inbox) {
		return post() == http.StatusOK, comms.Message{}
	}
	got := make(chan comms.Message, 1)
	go func() {
		select {
		case m := <-p.full.inbox:
			if m.Done != nil {
				m.Done(nil)
			}
			got <- m
		case <-time.After(time.Second):
			got <- comms.Message{}
		}
	}()
	if post() != http.StatusOK {
		return false, comms.Message{}
	}
	return true, <-got
}

func TestWhatsAppConforms(t *testing.T) {
	commstest.Run(t, &wacliProvider{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Supported(),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapTypedSend:       comms.Supported(),
		comms.CapFullInbox:       comms.Supported(),
		comms.CapAttachments:     comms.Supported(),
		comms.CapRevisions:       comms.Unsupported("wacli's webhook carries no edit or deletion events"),
		comms.CapThreadReply:     comms.Unsupported("WhatsApp has no threads"),
		comms.CapSendRecorded:    comms.Supported(),
	}, commstest.NotChecked))
}

// With durable acknowledgement, the webhook answers 200 only once the message
// is handled, and asks wacli to try again when handling fails.
func TestTheWebhookAnswersOnlyOnceTheMessageIsHandled(t *testing.T) {
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	w := New("acct-a", "/nonexistent/wacli", "", "", zap.NewNop())
	it := commstest.Item{Account: "acct-a", Chat: "c", ID: "d1", Sender: "p1", Text: "hi", Audience: comms.AudienceDM}
	for _, tc := range []struct {
		err  error
		want int
	}{{nil, http.StatusOK}, {errFailedStore, http.StatusServiceUnavailable}} {
		go func() {
			m := <-w.inbox
			m.Done(tc.err)
		}()
		rec := httptest.NewRecorder()
		w.HandleWebhook(rec, httptest.NewRequest(http.MethodPost, "/wacli", bytes.NewReader(webhookBody(it))))
		if rec.Code != tc.want {
			t.Errorf("handled with %v: answered %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

var errFailedStore = errors.New("store failed")

func messageType(it commstest.Item) string {
	if it.File != "" {
		return "document"
	}
	return "text"
}

func (*wacliProvider) RepliesToUs() {}

func (*wacliProvider) NoProviderWait() string {
	return "a bridge that is not connected names no wait; the adapter's own is used"
}

// Post posts the item to the webhook while handle answers for the manager.
func (*wacliProvider) Post(t *testing.T, it commstest.Item, handle func(comms.Message)) bool {
	old := durableAckWait
	durableAckWait = 200 * time.Millisecond
	defer func() { durableAckWait = old }()
	w := New(it.Account, "/nonexistent/wacli", "", "", zap.NewNop())
	go func() { handle(<-w.inbox) }()
	rec := httptest.NewRecorder()
	w.HandleWebhook(rec, httptest.NewRequest(http.MethodPost, "/wacli", bytes.NewReader(webhookBody(it))))
	return rec.Code == http.StatusOK
}
