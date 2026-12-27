package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

type chatOps struct {
	*memberFake
	m *agentchat.Manager
}

func (o chatOps) AgentChats() *agentchat.Manager { return o.m }

// goneHost is a container out of reach: nothing here needs an answer from one.
type goneHost struct{}

func (goneHost) Prepare(context.Context, string, int, io.Reader) error { return errors.New("gone") }
func (goneHost) Start(context.Context, agentchat.Turn) error           { return errors.New("gone") }
func (goneHost) Look(context.Context, string, string) (agentchat.Seen, error) {
	return agentchat.Seen{}, errors.New("gone")
}
func (goneHost) End(context.Context, string) error { return nil }

const chatGroups = `groups:
  developers:
    logins: [ada@example.com]
    allow:
      - {api: agents.chat, profiles: [helpdesk], open: 2, day: 3, turns: 7}
      - {api: agents.chat, profiles: [other], open: 1}
  readers:
    domain: example.org
    allow:
      - {api: agents.chat, profiles: [other], sessions: all}
  nochat:
    logins: [ram@example.com]
    allow: [{api: tasks.view}]
profiles:
  helpdesk: {about: Questions, agents: [agent-07]}
  other: {agents: [agent-08]}
  hidden: {agents: [agent-08]}
`

func newAgentChatRig(t *testing.T) (*memberRig, *agentchat.Manager) {
	m := newMemberRig(t, chatGroups)
	db, err := ledger.Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	man := &agentchat.Manager{DB: db, Config: m.g.Config, Log: t.Logf, Free: func(string) (string, bool) { return "", false },
		May:  func(c agentchat.Chat) bool { return m.g.MayChat(c, func(string) bool { return true }) },
		Host: func(string) agentchat.Host { return goneHost{} }}
	if err := man.Load(); err != nil {
		t.Fatal(err)
	}
	m.api = Handler(WithAccess(chatOps{m.f, man}, m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	return m, man
}

func (m *memberRig) chat(ip, body string) fleetapi.ChatSession {
	m.t.Helper()
	rec := m.do(ip, "POST", chats, body)
	var s fleetapi.ChatSession
	if json.Unmarshal(rec.Body.Bytes(), &s); rec.Code != 200 || s.ID == "" {
		m.t.Fatalf("create %s: %d %s", body, rec.Code, rec.Body)
	}
	return s
}

func TestWhoMayChatWithAnAgent(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	if b := m.do(adaIP, "GET", "/v1/chat/profiles", "").Body.String(); !strings.Contains(b, `"helpdesk"`) || strings.Contains(b, "hidden") || strings.Contains(b, "agent-07") {
		t.Errorf("profiles: %s", b)
	}
	s := m.chat(adaIP, `{"profile":"helpdesk","title":"T","text":"`+secretWords+`"}`)
	if s.Status != fleetapi.ChatQueued || s.Place != 1 || s.Owner != "ada@example.com" || s.Profile != "helpdesk" || s.Dir != "" {
		t.Errorf("made %+v", s)
	}
	o := m.chat(adaIP, `{"profile":"other"}`)
	one, two := chats+"/"+s.ID, chats+"/"+o.ID
	for _, ip := range []string{bobIP, ramIP, sharedIP, eveIP, outIP} { // bob has sessions: all, of the profile other alone
		for _, ask := range []string{"GET " + one, "GET " + one + "/messages", "POST " + one + "/messages", "DELETE " + one} {
			method, path, _ := strings.Cut(ask, " ")
			rec := m.do(ip, method, path, `{"text":"x"}`)
			if rec.Code != 403 && rec.Code != 404 || strings.Contains(rec.Body.String(), secretWords) {
				t.Errorf("%s %s: %d %s", ip, ask, rec.Code, rec.Body)
			}
		}
	}
	m.codes(bobIP, map[string]int{"GET " + two: 200, "GET " + two + "/messages": 200})
	if a, b := m.do(bobIP, "GET", one, ""), m.do(bobIP, "GET", chats+"/agent-none", ""); strings.ReplaceAll(a.Body.String(), s.ID, "") != strings.ReplaceAll(b.Body.String(), "agent-none", "") {
		t.Errorf("another's is told from none: %s %s", a.Body, b.Body)
	}
	for ip, n := range map[string]int{adaIP: 2, bobIP: 1, opIP: 2} {
		var l fleetapi.ChatList
		if json.Unmarshal(m.do(ip, "GET", chats, "").Body.Bytes(), &l); len(l.Sessions) != n {
			t.Errorf("%s lists %+v", ip, l.Sessions)
		}
	}
	for body, code := range map[string]int{
		`{"profile":"hidden"}`: 403, `{"profile":"none"}`: 403, `{"profile":"helpdesk","dir":"/"}`: 400, `{"profile":"helpdesk","model":"opus"}`: 400,
		`{"profile":"helpdesk","title":"a\u001b]0;x\u0007"}`: 400, `{"profile":"other"}`: 429,
	} {
		if rec := m.do(adaIP, "POST", chats, body); rec.Code != code {
			t.Errorf("%s: %d, want %d: %s", body, rec.Code, code, rec.Body)
		}
	}
	if rec := m.do(bobIP, "POST", chats, `{"dir":"/"}`); rec.Code == 200 {
		t.Error("a session on the host by an agent's right")
	}
	// Two open and three a day are helpdesk's own counts.
	x := m.chat(adaIP, `{"profile":"helpdesk"}`)
	if l := m.g.ChatTurns(agentchat.Chat{Profile: "helpdesk", Owner: "ada@example.com", Device: man.All()[0].Device}); len(l) != 1 || l[0].Most != 7 || !l[0].Of("helpdesk") || l[0].Of("other") {
		t.Errorf("the answers of a day: %+v", l)
	}
	m.codes(adaIP, map[string]int{"DELETE " + chats + "/" + x.ID: 200})
	m.chat(adaIP, `{"profile":"helpdesk"}`)
	m.codes(adaIP, map[string]int{"DELETE " + one: 200, "GET " + one + "/messages": 200, "POST " + one + "/messages": 400})
	if rec := m.do(adaIP, "POST", one+"/messages", `{"text":"x"}`); rec.Code != 409 {
		t.Errorf("a word to an ended one: %d", rec.Code)
	}
	if rec := m.do(adaIP, "POST", chats, `{"profile":"helpdesk"}`); rec.Code != 429 || !strings.Contains(rec.Body.String(), "24 hours") {
		t.Errorf("the fourth of the day: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, m.api, "GET", "/v1/chat/profiles", "full", ""); rec.Code != 403 {
		t.Errorf("a token opens it: %d", rec.Code)
	}
	b, _ := json.Marshal(m.f.uses)
	if !strings.Contains(string(b), `"agents.chat"`) || strings.Contains(string(b), secretWords) {
		t.Errorf("the log: %s", b)
	}
}

// A right that goes ends the poll, stops the send, and the waiting message is not said.
func TestAnAgentChatEndsWithItsRight(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"one"}`)
	path := chats + "/" + s.ID + "/messages"
	var l fleetapi.ChatMessages
	json.Unmarshal(m.do(adaIP, "GET", path, "").Body.Bytes(), &l)
	if len(l.Messages) != 1 || l.Messages[0].Text != "one" || l.Cursor == "" {
		t.Fatalf("read %+v", l)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- m.do(adaIP, "GET", path+"?wait=50&after="+l.Cursor, "") }()
	time.Sleep(200 * time.Millisecond)
	m.write(strings.Replace(chatGroups, "ada@example.com", "zoe@example.com", 1))
	m.g.now()
	select {
	case rec := <-done:
		if rec.Code != 403 {
			t.Errorf("the poll: %d %s", rec.Code, rec.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the poll outlives the right")
	}
	man.Step(t.Context(), time.Now())
	if c, _ := man.Get(s.ID); c.Turn != nil {
		t.Error("the message is said after the right went")
	}
	m.codes(adaIP, map[string]int{"POST " + path: 403, "GET " + path: 403})
}

func TestAPollWakesAndCursorsAreChecked(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	s := m.chat(adaIP, `{"profile":"helpdesk"}`)
	path := chats + "/" + s.ID + "/messages"
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- m.do(adaIP, "GET", path+"?wait=50", "") }()
	time.Sleep(100 * time.Millisecond)
	if rec := m.do(adaIP, "POST", path, `{"text":"hello"}`); rec.Code != 200 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	select {
	case rec := <-done:
		if !strings.Contains(rec.Body.String(), "hello") {
			t.Errorf("woke with %s", rec.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the poll does not wake")
	}
	first := m.do(adaIP, "POST", path, `{"text":"again","id":"client-id-1"}`).Body.String()
	if b := m.do(adaIP, "POST", path, `{"text":"again","id":"client-id-1"}`).Body.String(); b != first || !strings.Contains(b, `"message"`) {
		t.Errorf("sent again: %s, first %s", b, first)
	}
	if b := m.do(adaIP, "GET", path, "").Body.String(); strings.Count(b, "again") != 1 || strings.Count(b, `"state":"waiting"`) != 2 {
		t.Errorf("listed: %s", b)
	}
	for _, id := range []string{"short", "UPPER-CASE", "a b c d e f", strings.Repeat("a", 65)} {
		if rec := m.do(adaIP, "POST", path, `{"text":"x","id":"`+id+`"}`); rec.Code != 400 {
			t.Errorf("id %q: %d", id, rec.Code)
		}
	}
	m.codes(adaIP, map[string]int{"GET " + path + "?after=x": 400, "GET " + path + "?after=-1": 400, "GET " + path + "?wait=x": 400})
}

// Where a session may start is the desk's to say, for who may talk to an agent too: it was
// answered with the list of the chats.
func TestTheFoldersAreNotTheChats(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	m.chat(adaIP, `{"profile":"helpdesk"}`)
	if rec := m.do(adaIP, "GET", fleetapi.PathChatFolders, ""); rec.Code == 200 || strings.Contains(rec.Body.String(), `"sessions"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
