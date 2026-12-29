package server

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func oneChat(t *testing.T, r *httptest.ResponseRecorder) (s fleetapi.ChatSession) {
	t.Helper()
	if json.Unmarshal(r.Body.Bytes(), &s); r.Code != 200 || s.ID == "" {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	return s
}

// A slow network never makes two sessions, over a restart of fleetd too.
func TestAStartOnTheHostIsOnce(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	body := `{"dir":"` + c.root + `","text":"hello there","id":"request-1"}`
	ids := make([]string, 4)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			var s fleetapi.ChatSession
			json.Unmarshal(c.do(outIP, "POST", chats, body).Body.Bytes(), &s)
			ids[i] = s.ID
		})
	}
	wg.Wait()
	c.stop()
	c.start()
	ids = append(ids, oneChat(t, c.do(outIP, "POST", chats, body)).ID)
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("made %q", ids)
		}
	}
	if r := c.do(outIP, "POST", chats, strings.Replace(body, "hello", "other", 1)); r.Code != 409 {
		t.Errorf("another request with its id: %d %s", r.Code, r.Body)
	}
	if r := c.do(outIP, "POST", chats, strings.Replace(body, "request-1", "no", 1)); r.Code != 400 {
		t.Errorf("a bad id: %d", r.Code)
	}
}

func TestSeveralChatsWithoutASubject(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	m.write(subjectGroups)
	the := m.chat(adaIP, `{"profile":"helpdesk","text":"The one"}`)
	words := "Where are the prices of the shop rounded, and who says how it is to be done?"
	own := m.chat(adaIP, `{"profile":"helpdesk","new":true,"text":"`+words+`","id":"request-1"}`)
	if own.ID == the.ID || own.Existing || own.Message == "" || own.State != fleetapi.ChatWorking {
		t.Fatalf("made %+v", own)
	}
	if again := m.chat(adaIP, `{"profile":"helpdesk","new":true,"text":"`+words+`","id":"request-1"}`); again.ID != own.ID || again.Message != own.Message {
		t.Errorf("asked again: %+v", again)
	}
	if own.Title != "Where are the prices of the shop rounded, and who says how" {
		t.Errorf("title %q", own.Title)
	}
	if s := m.chat(adaIP, `{"profile":"helpdesk","text":"more"}`); s.ID != the.ID || !s.Existing {
		t.Errorf("an older client's start: %+v", s)
	}
	one := chats + "/" + own.ID
	if s := oneChat(t, m.do(adaIP, "PATCH", one, `{"title":"Prices"}`)); s.Title != "Prices" {
		t.Errorf("renamed: %+v", s)
	}
	for _, bad := range []string{`{"title":""}`, `{"title":"a\nb"}`, `{"title":"x","subject":"y"}`, `{"title":"` + strings.Repeat("x", 201) + `"}`} {
		if r := m.do(adaIP, "PATCH", one, bad); r.Code != 400 {
			t.Errorf("%s: %d", bad, r.Code)
		}
	}
	m.codes(ramIP, map[string]int{"PATCH " + one: 403, "POST " + one + "/read": 403})
	// The last spoken in comes first, when it is asked for.
	var l fleetapi.ChatList
	json.Unmarshal(m.do(adaIP, "GET", chats+"?order=newest", "").Body.Bytes(), &l)
	if len(l.Sessions) != 2 || l.Sessions[0].ID != the.ID || l.Sessions[0].Last == nil || l.Sessions[0].Last.Text != "more" {
		t.Errorf("newest first: %+v", l.Sessions)
	}
	if r := m.do(adaIP, "GET", chats+"?order=x", ""); r.Code != 400 {
		t.Errorf("another order: %d", r.Code)
	}
	for range 3 {
		m.chat(adaIP, `{"profile":"helpdesk","new":true}`)
	}
	if r := m.do(adaIP, "POST", chats, `{"profile":"helpdesk","new":true}`); r.Code != 429 {
		t.Errorf("beyond the group's open: %d %s", r.Code, r.Body)
	}
}

func TestUnread(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"one"}`)
	n := func() int {
		var l fleetapi.ChatList
		json.Unmarshal(m.do(adaIP, "GET", chats, "").Body.Bytes(), &l)
		if len(l.Sessions) != 1 || l.Sessions[0].Unread == nil {
			t.Fatalf("listed %+v", l.Sessions)
		}
		return *l.Sessions[0].Unread
	}
	if n() != 0 {
		t.Error("one's own words are not unread")
	}
	id := agentSays(t, man, s.ID, "Here.")
	if n() != 1 {
		t.Error("an answer is unread")
	}
	read := chats + "/" + s.ID + fleetapi.PathChatRead
	for _, x := range []struct {
		body string
		code int
		left int
	}{{`{"upto":"` + s.Message + `"}`, 200, 1}, {`{"upto":"` + id + `"}`, 200, 0}, {`{"upto":"` + s.Message + `"}`, 200, 0}, {`{"upto":"999"}`, 400, 0}, {`{"upto":"x"}`, 400, 0}} {
		if r := m.do(adaIP, "POST", read, x.body); r.Code != x.code || n() != x.left {
			t.Errorf("%s: %d %s, %d left", x.body, r.Code, r.Body, n())
		}
	}
}

// agentSays files an answer of the chat's agent, and is its id.
func agentSays(t *testing.T, man *agentchat.Manager, chat, text string) string {
	t.Helper()
	c, _ := man.Get(chat)
	if err := man.DB.SaveChat(chat, func(int64) any { return c }, &ledger.ChatMessage{Role: fleetapi.TurnAssistant, Text: text, At: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	m, err := man.LastMessage(chat)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(m.ID, 10)
}
