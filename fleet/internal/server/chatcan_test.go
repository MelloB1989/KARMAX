package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// canIn is can as the answer's own bytes have it, "missing" when they do not.
func canIn(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s map[string]json.RawMessage
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if v, ok := s["can"]; ok {
		return string(v)
	}
	return "missing"
}

func canOne(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return canIn(t, rec.Body.Bytes())
}

// canList is can of the session with that id in the list.
func canList(t *testing.T, rec *httptest.ResponseRecorder, id string) string {
	t.Helper()
	var l struct{ Sessions []json.RawMessage }
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil || rec.Code != 200 {
		t.Fatalf("%v: %d %s", err, rec.Code, rec.Body)
	}
	for _, raw := range l.Sessions {
		var s fleetapi.ChatSession
		if json.Unmarshal(raw, &s); s.ID == id {
			return canIn(t, raw)
		}
	}
	t.Fatalf("no %s in %s", id, rec.Body)
	return ""
}

// A client reads a missing can as an older fleetd's, where everything is
// offered: who may do nothing is told so, with [].
func TestWhoMayDoNothingIsToldSo(t *testing.T) {
	t.Parallel()
	c := deskRig(t)
	for _, k := range []struct{ who, ip, id, want string }{
		{"a reader", outIP, "lead-shop", `[]`},
		{"a writer, one it only reads", friendIP, "lead-shop", `[]`},
		{"a writer", friendIP, "lead-docs", `["send"]`},
		{"a helper", ramIP, "lead-shop", `["answer"]`},
	} {
		if got := canList(t, c.do(k.ip, "GET", chats, ""), k.id); got != k.want {
			t.Errorf("%s, in the list: can is %s, want %s", k.who, got, k.want)
		}
		if got := canOne(t, c.do(k.ip, "GET", chats+"/"+k.id, "")); got != k.want {
			t.Errorf("%s, the one: can is %s, want %s", k.who, got, k.want)
		}
	}
	c.f.set("lead-docs", func(s *fleetapi.DeskSession) { s.Running = false })
	if got := canOne(t, c.do(friendIP, "GET", chats+"/lead-docs", "")); got != `[]` {
		t.Errorf("a writer, once it is over: can is %s", got)
	}
	// tmux did not answer: it has not ended, and the client asks for can once.
	c.f.set("lead-docs", func(s *fleetapi.DeskSession) { s.Unseen = true })
	if got := canOne(t, c.do(friendIP, "GET", chats+"/lead-docs", "")); got != `["send"]` {
		t.Errorf("a writer, while nobody can look at it: can is %s", got)
	}
}

// The answer to a start is a session too.
func TestAStartSaysWhatOneMayDo(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	if got := canOne(t, c.do(opIP, "POST", chats, `{"dir":"`+c.root+`"}`)); got != `["send","answer","end"]` {
		t.Errorf("a chat session: can is %s", got)
	}
	d := deskRig(t)
	d.yaml(`groups:
  g:
    logins: [friend@example.com]
    user: builder
    allow: [{api: desk.create, sessions: ["job-*"], dirs: ["` + d.root + `"], models: [opus], open: 2}]
`)
	if got := canOne(t, d.do(friendIP, "POST", chats, `{"name":"job-1","dir":"`+d.root+`","model":"opus"}`)); got != `[]` {
		t.Errorf("a desk session of one who may only start it: can is %s", got)
	}
}

func TestAnAgentsChatSaysWhatOneMayDo(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	rec := m.do(adaIP, "POST", chats, `{"profile":"helpdesk","title":"One"}`)
	if got := canOne(t, rec); got != `["send","end"]` {
		t.Errorf("a start: can is %s", got)
	}
	var s fleetapi.ChatSession
	json.Unmarshal(rec.Body.Bytes(), &s)
	if got := canOne(t, m.do(adaIP, "PATCH", chats+"/"+s.ID, `{"subject":"shop-1"}`)); got != `["send","end"]` {
		t.Errorf("a subject given: can is %s", got)
	}
	if got := canList(t, m.do(adaIP, "GET", chats+"?subject=shop-1", ""), s.ID); got != `["send","end"]` {
		t.Errorf("by its subject: can is %s", got)
	}
}

// No way out writes null, whoever forgets to fill it in.
func TestCanIsNeverNull(t *testing.T) {
	t.Parallel()
	raw, _ := json.Marshal(chatView(fleetapi.DeskSession{Name: "chat-1"}))
	if !strings.Contains(string(raw), `"can":[]`) {
		t.Errorf("%s", raw)
	}
}
