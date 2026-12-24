package webhookchat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

type capture struct {
	urls   []string
	bodies []map[string]any
}

func (c *capture) server(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		c.urls = append(c.urls, r.URL.String())
		c.bodies = append(c.bodies, m)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestGoogleChatThreadsByKey(t *testing.T) {
	var c capture
	srv := c.server(t)
	ch := New("gchat", map[string]string{"preset": "googlechat", "url": srv.URL + "/v1/spaces/AAA/messages?key=k"}, zap.NewNop())
	thread, err := ch.PostThread(context.Background(), "", "", "🚨 incident")
	if err != nil || thread == "" {
		t.Fatalf("thread %q err %v", thread, err)
	}
	if _, err := ch.PostThread(context.Background(), "", thread, "update"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.urls[1], "threadKey="+thread) || !strings.Contains(c.urls[1], "key=k") {
		t.Fatalf("second post not in the thread: %s", c.urls[1])
	}
	if c.bodies[0]["text"] != "🚨 incident" {
		t.Fatalf("body %v", c.bodies[0])
	}
}

func TestNamedTargetsAndDiscordSplit(t *testing.T) {
	var c capture
	srv := c.server(t)
	ch := New("dc", map[string]string{"preset": "discord", "url.alerts": srv.URL + "/alerts"}, zap.NewNop())
	if err := ch.Send(context.Background(), "#alerts", strings.Repeat("x", 4000)); err != nil {
		t.Fatal(err)
	}
	if len(c.bodies) != 3 || !strings.HasSuffix(c.urls[0], "/alerts") || c.bodies[0]["content"] == nil {
		t.Fatalf("got %d posts to %v", len(c.bodies), c.urls)
	}
	if err := ch.Send(context.Background(), "nowhere", "hi"); err == nil {
		t.Fatal("an unknown target with no default url must fail")
	}
}

func TestInboundUnderstandsGoogleChatAndGenericJSON(t *testing.T) {
	ch := New("gchat", map[string]string{"preset": "googlechat", "inbound_token": "tok"}, zap.NewNop())
	post := func(body, token string) int {
		req := httptest.NewRequest("POST", "/comms/gchat?token="+token, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		ch.HandleInbound(w, req)
		return w.Code
	}
	if post(`{"text":"x"}`, "bad") != 401 {
		t.Fatal("token not enforced")
	}
	post(`{"type":"MESSAGE","message":{"name":"m1","text":"@KARMAX approve K7F2Q","argumentText":" approve K7F2Q",
	   "sender":{"displayName":"Maya","name":"users/1","type":"HUMAN"},"space":{"name":"spaces/AAA"}}}`, "tok")
	post(`{"text":"status","user":"raj","channel":"ops"}`, "tok")
	post(`{"type":"ADDED_TO_SPACE","space":{"name":"spaces/AAA"}}`, "tok")
	m1, m2 := <-ch.IncomingMessages(), <-ch.IncomingMessages()
	if m1.Content != "approve K7F2Q" || m1.SenderName != "Maya" || m1.ChannelID != "spaces/AAA" {
		t.Fatalf("google chat: %+v", m1)
	}
	if m2.Content != "status" || m2.ChannelID != "ops" || m2.SenderName != "raj" {
		t.Fatalf("generic: %+v", m2)
	}
	select {
	case m := <-ch.IncomingMessages():
		t.Fatalf("a space event is not a message: %+v", m)
	default:
	}
}

func TestGoogleChatSpaceTypeSetsIsGroup(t *testing.T) {
	ch := New("gchat", map[string]string{"preset": "googlechat"}, zap.NewNop())
	tests := []struct {
		name, space string
		group       bool
	}{
		{"named space", `{"name":"spaces/AAA","spaceType":"SPACE"}`, true},
		{"group chat", `{"name":"spaces/AAA","spaceType":"GROUP_CHAT"}`, true},
		{"legacy room", `{"name":"spaces/AAA","type":"ROOM"}`, true},
		{"unsaid", `{"name":"spaces/AAA"}`, true},
		{"direct message", `{"name":"spaces/DDD","spaceType":"DIRECT_MESSAGE"}`, false},
		{"legacy dm", `{"name":"spaces/DDD","type":"DM"}`, false},
		{"bot dm", `{"name":"spaces/DDD","singleUserBotDm":true}`, false},
	}
	for _, tt := range tests {
		raw := `{"type":"MESSAGE","message":{"name":"m1","text":"hi","sender":{"name":"users/1","type":"HUMAN"},"space":` + tt.space + `}}`
		msg, ok, _ := ch.parse([]byte(raw), "application/json")
		if !ok {
			t.Fatalf("%s: not a message", tt.name)
		}
		if g, _ := msg.Metadata["is_group"].(bool); g != tt.group {
			t.Errorf("%s: is_group = %v, want %v", tt.name, g, tt.group)
		}
		if msg.SenderID != "users/1" {
			t.Errorf("%s: sender = %q", tt.name, msg.SenderID)
		}
	}
}

func TestGenericPostThreadSendsAndReturnsThreadKey(t *testing.T) {
	var c capture
	srv := c.server(t)
	ch := New("bridge", map[string]string{"url": srv.URL}, zap.NewNop())
	thread, err := ch.PostThread(context.Background(), "", "", "🚨 incident")
	if err != nil || thread == "" {
		t.Fatalf("thread %q err %v", thread, err)
	}
	if c.bodies[0]["thread"] != thread {
		t.Fatalf("first post must carry the key it returns: %v", c.bodies[0])
	}
	if got, err := ch.PostThread(context.Background(), "", thread, "update"); err != nil || got != thread {
		t.Fatalf("rejoin returned %q err %v", got, err)
	}
	if c.bodies[1]["thread"] != thread {
		t.Fatalf("second post not in the thread: %v", c.bodies[1])
	}
	if err := ch.Send(context.Background(), "", "plain"); err != nil {
		t.Fatal(err)
	}
	if _, has := c.bodies[2]["thread"]; has {
		t.Fatalf("a plain Send is not threaded: %v", c.bodies[2])
	}
}

func TestOtherPresetsPayloadsUnchanged(t *testing.T) {
	var c capture
	srv := c.server(t)
	ch := New("sl", map[string]string{"preset": "slack", "url": srv.URL}, zap.NewNop())
	if got, _ := ch.PostThread(context.Background(), "", "", "hi"); got != "" {
		t.Fatalf("slack preset returns no thread, got %q", got)
	}
	if len(c.bodies[0]) != 1 {
		t.Fatalf("slack body %v", c.bodies[0])
	}
}

func TestInboundFormContentTypeWithJSONBody(t *testing.T) {
	ch := New("bridge", map[string]string{"inbound_token": "tok"}, zap.NewNop())
	req := httptest.NewRequest("POST", "/comms/bridge?token=tok", strings.NewReader(`{"text":"hello","user":"raj","thread":"T1"}`))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded") // what curl -d sends
	w := httptest.NewRecorder()
	ch.HandleInbound(w, req)
	if w.Code != 200 {
		t.Fatalf("code %d: %s", w.Code, w.Body)
	}
	select {
	case m := <-ch.IncomingMessages():
		if m.Content != "hello" || m.SenderName != "raj" || m.ReplyToID != "T1" {
			t.Fatalf("%+v", m)
		}
	default:
		t.Fatal("message silently dropped")
	}
}

func TestInboundFormEncodedStillWorks(t *testing.T) {
	ch := New("mm", map[string]string{"preset": "mattermost"}, zap.NewNop())
	req := httptest.NewRequest("POST", "/comms/mm", strings.NewReader("text=hi+there&user_name=raj&channel_name=ops"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	ch.HandleInbound(w, req)
	m := <-ch.IncomingMessages()
	if w.Code != 200 || m.Content != "hi there" || m.ChannelID != "ops" {
		t.Fatalf("%d %+v", w.Code, m)
	}
}

func TestInboundWithoutMessageIsRejected(t *testing.T) {
	ch := New("bridge", nil, zap.NewNop())
	for name, tc := range map[string][2]string{
		"empty json":   {"application/json", `{}`},
		"no text":      {"application/json", `{"user":"raj"}`},
		"not json":     {"application/json", `hello`},
		"form no text": {"application/x-www-form-urlencoded", `user_name=raj`},
		"bare text":    {"application/x-www-form-urlencoded", `just words`},
	} {
		req := httptest.NewRequest("POST", "/comms/bridge", strings.NewReader(tc[1]))
		req.Header.Set("Content-Type", tc[0])
		w := httptest.NewRecorder()
		ch.HandleInbound(w, req)
		if w.Code/100 != 4 || !strings.Contains(w.Body.String(), "error") {
			t.Errorf("%s: want 4xx with a reason, got %d %q", name, w.Code, w.Body)
		}
	}
	// A platform handshake and a non-message event are still acknowledged.
	req := httptest.NewRequest("POST", "/comms/bridge", strings.NewReader(`{"challenge":"abc"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	ch.HandleInbound(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "abc") {
		t.Fatalf("challenge: %d %s", w.Code, w.Body)
	}
}

// A Google Chat message says who can read its space, unknown when the space
// does not say, and whether it speaks to KARMAX.
func TestGoogleChatSaysItsAudienceAndWhetherItSpeaksToUs(t *testing.T) {
	ch := New("gchat", map[string]string{"preset": "googlechat"}, zap.NewNop())
	tests := []struct {
		name, space, extra string
		audience           comms.Audience
		addressed          bool
	}{
		{"space", `{"name":"spaces/AAA","spaceType":"SPACE"}`, ``, comms.AudienceGroup, false},
		{"space mention", `{"name":"spaces/AAA","spaceType":"SPACE"}`, `,"argumentText":" hi"`, comms.AudienceGroup, true},
		{"unsaid", `{"name":"spaces/AAA"}`, ``, comms.AudienceUnknown, false},
		{"direct message", `{"name":"spaces/DDD","spaceType":"DIRECT_MESSAGE"}`, ``, comms.AudienceDM, true},
	}
	for _, tt := range tests {
		raw := `{"type":"MESSAGE","message":{"name":"m1","text":"hi","sender":{"name":"users/1","type":"HUMAN"}` + tt.extra + `,"space":` + tt.space + `}}`
		msg, ok, _ := ch.parse([]byte(raw), "application/json")
		if !ok {
			t.Fatalf("%s: not a message", tt.name)
		}
		if msg.Audience != tt.audience || msg.AddressedToUs != tt.addressed {
			t.Errorf("%s: audience %q addressed %v, want %q %v", tt.name, msg.Audience, msg.AddressedToUs, tt.audience, tt.addressed)
		}
	}
}

// A channel without an inbound token refuses every post once tokens are
// required, and accepts as before while they are not.
func TestAChannelWithoutATokenRefusesWhenTokensAreRequired(t *testing.T) {
	ch := New("bridge", nil, zap.NewNop())
	post := func() int {
		rec := httptest.NewRecorder()
		ch.HandleInbound(rec, httptest.NewRequest("POST", "/comms/bridge", strings.NewReader(`{"text":"hello","user":"raj"}`)))
		return rec.Code
	}
	if code := post(); code != http.StatusOK {
		t.Fatalf("tokens not required: answered %d, want 200", code)
	}
	<-ch.in
	t.Setenv("KARMAX_COMMS_REQUIRE_TOKEN", "1")
	if code := post(); code != http.StatusUnauthorized {
		t.Fatalf("tokens required: answered %d, want 401", code)
	}
	if len(ch.in) != 0 {
		t.Fatal("a refused post reached the inbox")
	}
}

// A post to a channel without a token names nobody: its sender is marked
// unverified, and a post with the right token is not.
func TestASenderOnAChannelWithoutATokenIsUnverified(t *testing.T) {
	open := New("bridge", nil, zap.NewNop())
	rec := httptest.NewRecorder()
	open.HandleInbound(rec, httptest.NewRequest("POST", "/comms/bridge", strings.NewReader(`{"text":"hello","user":"raj"}`)))
	if m := <-open.in; !m.SenderUnverified || m.SenderVerified || !comms.Envelope(open, m).From.Unverified {
		t.Fatalf("sender on a channel without a token is not marked unverified: %+v", m)
	}
	locked := New("bridge", map[string]string{"inbound_token": "tok"}, zap.NewNop())
	locked.HandleInbound(httptest.NewRecorder(), httptest.NewRequest("POST", "/comms/bridge?token=tok", strings.NewReader(`{"text":"hello","user":"raj"}`)))
	if m := <-locked.in; m.SenderUnverified || !m.SenderVerified {
		t.Fatal("sender with the right token marked unverified")
	}
}

// A channel without a token says so for status; one with a token says nothing.
func TestAChannelWithoutATokenWarns(t *testing.T) {
	if w := New("bridge", nil, zap.NewNop()).Warnings(); len(w) != 1 || !strings.Contains(w[0], "inbound_token") {
		t.Fatalf("warnings %v", w)
	}
	if w := New("bridge", map[string]string{"inbound_token": "tok"}, zap.NewNop()).Warnings(); len(w) != 0 {
		t.Fatalf("warnings %v for a channel with a token", w)
	}
}

// With durable acknowledgement, a post is answered 200 only once the message
// is handled, and 503 when handling failed.
func TestAPostIsAnsweredOnlyOnceTheMessageIsHandled(t *testing.T) {
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	ch := New("bridge", map[string]string{"inbound_token": "tok"}, zap.NewNop())
	for _, tc := range []struct {
		err  error
		want int
	}{{nil, http.StatusOK}, {io.ErrUnexpectedEOF, http.StatusServiceUnavailable}} {
		go func() { (<-ch.in).Done(tc.err) }()
		rec := httptest.NewRecorder()
		ch.HandleInbound(rec, httptest.NewRequest("POST", "/comms/bridge?token=tok", strings.NewReader(`{"text":"hello","user":"raj"}`)))
		if rec.Code != tc.want {
			t.Errorf("handled with %v: answered %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

// A token in the address is kept by proxies and access logs. With tokens
// required it is refused unless the channel allows it; without, it is
// accepted as before. A header always works, and a wrong token never does.
func TestATokenInTheAddressNeedsTheSettingOnceTokensAreRequired(t *testing.T) {
	post := func(ch *Channel, target string, header string) int {
		req := httptest.NewRequest("POST", target, strings.NewReader(`{"text":"hello","user":"raj"}`))
		if header != "" {
			req.Header.Set("X-Karmax-Token", header)
		}
		rec := httptest.NewRecorder()
		ch.HandleInbound(rec, req)
		return rec.Code
	}
	strict := New("bridge", map[string]string{"inbound_token": "tok"}, zap.NewNop())
	allowed := New("bridge", map[string]string{"inbound_token": "tok", "allow_query_token": "true"}, zap.NewNop())
	if code := post(strict, "/comms/bridge?token=tok", ""); code != http.StatusOK {
		t.Fatalf("switch off, token in the address: answered %d, want 200 as before", code)
	}
	t.Setenv("KARMAX_COMMS_REQUIRE_TOKEN", "1")
	if code := post(strict, "/comms/bridge?token=tok", ""); code != http.StatusUnauthorized {
		t.Fatalf("token in the address without the setting: answered %d, want 401", code)
	}
	if code := post(allowed, "/comms/bridge?token=tok", ""); code != http.StatusOK {
		t.Fatalf("token in the address with the setting: answered %d, want 200", code)
	}
	if code := post(strict, "/comms/bridge", "tok"); code != http.StatusOK {
		t.Fatalf("token in a header: answered %d, want 200", code)
	}
	if code := post(allowed, "/comms/bridge?token=tok2", "tok3"); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: answered %d, want 401", code)
	}
	if w := allowed.Warnings(); len(w) != 1 || !strings.Contains(w[0], "allow_query_token") {
		t.Fatalf("warnings %v, want one about allow_query_token", w)
	}
}

// An ordinary reply to a Google Chat message lands in the thread the message
// came in, not in a new one; a send long after it starts its own thread.
func TestAnOrdinaryReplyStaysInThePersonsThread(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		th, _ := body["thread"].(map[string]any)
		name, _ := th["name"].(string)
		got = append(got, name+"|"+r.URL.Query().Get("messageReplyOption"))
		_, _ = io.WriteString(w, `{"name":"spaces/S1/messages/x"}`)
	}))
	defer srv.Close()
	ch := New("gchat", map[string]string{"preset": "googlechat", "url": srv.URL}, zap.NewNop())
	event := `{"type":"MESSAGE","message":{"name":"spaces/S1/messages/m1","text":"hi","sender":{"name":"users/1","displayName":"Raj"},` +
		`"space":{"name":"spaces/S1","type":"ROOM"},"thread":{"name":"spaces/S1/threads/T1"}}}`
	ch.HandleInbound(httptest.NewRecorder(), httptest.NewRequest("POST", "/comms/gchat", strings.NewReader(event)))
	<-ch.in
	if err := ch.Send(context.Background(), "spaces/S1", "hello back"); err != nil {
		t.Fatal(err)
	}
	if want := "spaces/S1/threads/T1|REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD"; len(got) != 1 || got[0] != want {
		t.Fatalf("reply posted as %v, want %s", got, want)
	}
	ch.lastThread["spaces/S1"] = heardIn{thread: "spaces/S1/threads/T1", at: time.Now().Add(-time.Hour)}
	if err := ch.Send(context.Background(), "spaces/S1", "later"); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(got[1], "spaces/S1/threads/T1") {
		t.Fatalf("a send an hour later went to the old thread: %v", got)
	}
}
