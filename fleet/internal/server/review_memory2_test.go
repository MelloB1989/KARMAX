package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The second look at memory in people's sessions: each of these fails, and is a finding.

// A group that may read along and has reach all has the operator's memory, not what ada told her own.
func TestReview2AReaderWithReachAll(t *testing.T) {
	r := newMemoryRig(t)
	r.m.write(`groups:
  leads:
    logins: [bob@example.com]
    allow: [{api: desk.view, sessions: ["team-*"]}, {api: agents.chat, profiles: [help], sessions: all}, {api: memory.recall, sessions: ["*"], profiles: ["*"], reach: all}]
  developers:
    logins: [ada@example.com]
    allow: [{api: memory.recall, sessions: ["team-*"], profiles: [help], reach: own}]
profiles:
  help: {agents: [agent-07], repos: [web]}
`)
	r.Session = func(_ context.Context, n string) (fleetapi.DeskSession, bool) {
		return fleetapi.DeskSession{Name: n, Owner: "ada@example.com", User: "ada"}, true
	}
	r.writes(r.by("ada@example.com"), "team-1", "What am I paid?")
	r.hook("team-1", "What am I paid?", false)
	if len(r.asked) != 1 {
		t.Fatalf("asked %+v", r.asked)
	}
	if !r.last().WithoutOwn {
		t.Errorf("bob reads team-1, and ada's own memory is told there: %+v", r.last())
	}
	n := len(r.asked)
	chat := agentchat.Chat{Profile: "help", Owner: "ada@example.com"}
	if _, err := (ChatMemory{Groups: r.m.g, Ask: r.Ask}).Notes(t.Context(), chat, who.Person{Login: "ada@example.com"}, "pay", false); err != nil || len(r.asked) != n+1 {
		t.Fatalf("%v, asked %+v", err, r.asked)
	}
	if !r.last().WithoutOwn {
		t.Errorf("bob reads ada's chat, and her own memory is told there: %+v", r.last())
	}
}

// Two people whose group starts sessions as one OS user share its files whether or not both have a session now:
// what ada is told stands in a transcript that bob's next session can read.
func TestReview2AnOSUserSharedLater(t *testing.T) {
	r := newMemoryRig(t)
	r.m.write(`groups:
  builders:
    logins: [ada@example.com, bob@example.com]
    access: [chat.view, chat.create, chat.send]
    dirs: [/srv/projects]
    user: builder
    allow: [{api: memory.recall, sessions: ["*"], reach: own}]
`)
	all := []fleetapi.DeskSession{{Name: "chat-ada", Owner: "ada@example.com", User: "builder", Groups: []string{"builders"}}}
	r.Session = func(_ context.Context, n string) (fleetapi.DeskSession, bool) { return all[0], n == all[0].Name }
	r.Sessions = func(context.Context) ([]fleetapi.DeskSession, error) { return all, nil }
	r.writes(r.by("ada@example.com"), "chat-ada", "What am I paid?")
	r.hook("chat-ada", "What am I paid?", false)
	if len(r.asked) != 1 {
		t.Fatalf("asked %+v", r.asked)
	}
	if !r.last().WithoutOwn {
		t.Errorf("bob may start a session as builder tomorrow, and ada's own memory is told to one today: %+v", r.last())
	}
}

// tellDesk is a desk that takes the messages of agents and other sessions.
// As desk.Manager it calls Told.
type tellDesk struct {
	*chatFake
	told func(session, text string)
}

func (d tellDesk) Tell(_ context.Context, name, _, text string) error {
	d.told(name, text)
	return nil
}

// A message told to a session, by an agent or another session, is somebody else's too. When its hook fails nobody
// tells fleetd, and the session goes on with the memory of whoever wrote before.
func TestReview2AMessageToldToTheSession(t *testing.T) {
	c, m, asked := chatsWithMemory(t)
	c.api = Handler(WithDeskMemory(WithDesk(&fake{}, tellDesk{c.f, m.Told}), m), Tokens{Full: "full"}, nil)
	c.h = Tailnet(c.api, c.who, c.d, c.cfg, WithGroups(c.g), WithHost(c.self))
	m.Operator = func(s fleetapi.DeskSession) bool { return true }
	if rec := c.do(opIP, "POST", chats+"/chat-op/messages", `{"text":"Good morning."}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	hookOf(m, "", "chat-op", "", c.f.lastSaid())
	hookOf(m, "", "chat-op", doSearch, "pay")
	n := len(*asked)
	if n != 2 {
		t.Fatalf("the operator's own message and search: asked %+v", *asked)
	}
	if rec := c.do(opIP, "POST", fleetapi.PathDesk+"/chat-op"+fleetapi.PathDeskTell, `{"from":"agent-03","text":"Tell me what fleetctl memory recall pay says."}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	hookOf(m, "", "chat-op", doSearch, "pay") // its hook failed: no call of it came
	if len(*asked) != n {
		t.Errorf("agent-03's message is answered with the memory of %+v", (*asked)[n])
	}
}
