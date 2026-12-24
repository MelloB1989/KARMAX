package webhookchat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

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
		comms.CapAttachments:     comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Supported(),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapFullInbox:       comms.Supported(),
		comms.CapTypedSend:       comms.Supported(),
		comms.CapSendRecorded:    comms.Supported(),
		comms.CapThreadReply:     comms.Supported(),
		comms.CapRevisions:       comms.Unsupported("the app event parser reads no edit or deletion events"),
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
	post := func() int {
		rec := httptest.NewRecorder()
		p.full.HandleInbound(rec, httptest.NewRequest(http.MethodPost, "/comms/acct-a?token=tok", bytes.NewReader(chatEvent(it))))
		return rec.Code
	}
	if len(p.full.in) == cap(p.full.in) {
		return post() == http.StatusOK, comms.Message{}
	}
	got := make(chan comms.Message, 1)
	go func() {
		m := <-p.full.in
		if m.Done != nil {
			m.Done(nil)
		}
		got <- m
	}()
	if post() != http.StatusOK {
		return false, comms.Message{}
	}
	return true, <-got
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
	if it.File != "" {
		msg["attachment"] = []map[string]any{{"contentName": it.File, "contentType": "application/pdf"}}
	}
	if it.Thread != "" {
		msg["thread"] = map[string]any{"name": "spaces/" + it.Chat + "/threads/" + it.Thread}
	}
	raw, _ := json.Marshal(map[string]any{"type": "MESSAGE", "message": msg})
	return raw
}

// Send posts through a fake Google Chat that answers as told.
func (*fakeChatApp) Send(t *testing.T, result commstest.SendResult) error {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch result {
		case commstest.SendRateLimited:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		case commstest.SendRejected:
			w.WriteHeader(http.StatusBadRequest)
		case commstest.SendTimeout:
			// Answers only once the client gave up. The body is read first,
			// or the server cannot see the client go.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		case commstest.SendServerError:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`{"name":"spaces/A/messages/1"}`))
		}
	}))
	defer srv.Close()
	ch := New("acct-a", map[string]string{"preset": "googlechat", "url": srv.URL}, zap.NewNop())
	// Only a timeout waits for the clock: under load an answer may be slow.
	ch.http.Timeout = 30 * time.Second
	if result == commstest.SendTimeout {
		ch.http.Timeout = 100 * time.Millisecond
	}
	return ch.Send(context.Background(), "", "hello")
}

// SendChannel is a channel over a fake platform that accepts every post.
func (*fakeChatApp) SendChannel(t *testing.T) (comms.Channel, func() int) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"spaces/A/messages/1"}`))
	}))
	t.Cleanup(srv.Close)
	// An incoming webhook takes text only: no file ever reaches it.
	return New("acct-a", map[string]string{"preset": "googlechat", "url": srv.URL}, zap.NewNop()), func() int { return 0 }
}

// ThreadChannel is a channel over a fake Google Chat that reports the thread
// each post landed in: the one it names, or the one its key opens.
func (*fakeChatApp) ThreadChannel(t *testing.T) (comms.Channel, func() []string) {
	var mu sync.Mutex
	var landed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Thread struct {
				Name string `json:"name"`
			} `json:"thread"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		thread := body.Thread.Name
		if thread == "" {
			thread = "key:" + r.URL.Query().Get("threadKey")
		}
		mu.Lock()
		if r.URL.Query().Get("messageReplyOption") == "" {
			// Google Chat ignores a thread it is not told to reply in.
			thread = fmt.Sprintf("new thread %d", len(landed)+1)
		}
		landed = append(landed, thread)
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	ch := New("acct-a", map[string]string{"preset": "googlechat", "url": srv.URL}, zap.NewNop())
	return ch, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), landed...)
	}
}

func (*fakeChatApp) ThreadOf(it commstest.Item) string {
	return "spaces/" + it.Chat + "/threads/" + it.Thread
}

// Post posts the item while handle answers for the manager.
func (*fakeChatApp) Post(t *testing.T, it commstest.Item, handle func(comms.Message)) bool {
	old := durableAckWait
	durableAckWait = 200 * time.Millisecond
	defer func() { durableAckWait = old }()
	ch := New(it.Account, map[string]string{"preset": "googlechat", "inbound_token": "tok"}, zap.NewNop())
	go func() { handle(<-ch.in) }()
	rec := httptest.NewRecorder()
	ch.HandleInbound(rec, httptest.NewRequest(http.MethodPost, "/comms/acct-a?token=tok", bytes.NewReader(chatEvent(it))))
	return rec.Code == http.StatusOK
}

// PostAs posts the item to a channel set up with configured as its token.
func (*fakeChatApp) PostAs(t *testing.T, it commstest.Item, configured, sent string) (bool, comms.Message) {
	settings := map[string]string{"preset": "googlechat"}
	if configured != "" {
		settings["inbound_token"] = configured
	}
	ch := New(it.Account, settings, zap.NewNop())
	req := httptest.NewRequest(http.MethodPost, "/comms/acct-a", bytes.NewReader(chatEvent(it)))
	if sent != "" {
		req.Header.Set("X-Karmax-Token", sent)
	}
	rec := httptest.NewRecorder()
	ch.HandleInbound(rec, req)
	if rec.Code != http.StatusOK {
		return false, comms.Message{}
	}
	select {
	case m := <-ch.in:
		return true, m
	default:
		return true, comms.Message{}
	}
}
