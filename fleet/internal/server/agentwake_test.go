package server

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A sleeping chat that is written to is open again, so there must be room for it.
func TestWakingAChatNeedsRoom(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	m.write(`groups:
  readers:
    logins: [bob@example.org]
    allow:
      - {api: agents.chat, profiles: [helpdesk], open: 1}
      - {api: agents.chat, profiles: [other], open: 3}
profiles:
  helpdesk: {agents: [agent-07]}
  other: {agents: [agent-07]}
`)
	x := agentchat.Chat{Owner: "bob@example.org", Profile: "helpdesk"}
	one, other := x, x
	other.Profile = "other"
	if err := m.g.ChatWake(x, []agentchat.Chat{other, other}); err != nil {
		t.Errorf("those of another entry: %v", err)
	}
	if err := m.g.ChatWake(x, []agentchat.Chat{one}); err == nil {
		t.Error("beyond open")
	}
	x.Admin = true
	if err := m.g.ChatWake(x, []agentchat.Chat{one}); err != nil {
		t.Errorf("an admin's: %v", err)
	}
	if err := m.g.ChatWake(x, make([]agentchat.Chat, fleetapi.ChatMaxOpen)); err == nil {
		t.Error("beyond an admin's")
	}
}
