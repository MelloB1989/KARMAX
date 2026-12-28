package server

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

const reachGroups = `groups:
  operators:
    logins: [op@example.net]
    allow:
      - {api: desk.send, sessions: ["*"]}
      - {api: memory.recall, sessions: ["*"], profiles: ["*"], reach: all}
  developers:
    logins: [ada@example.com]
    allow:
      - {api: desk.view, sessions: ["team-*"]}
      - {api: agents.chat, profiles: [help]}
      - {api: memory.recall, sessions: ["team-*"], profiles: [help], reach: organisation}
  readers:
    logins: [bob@example.com]
    allow:
      - {api: agents.chat, profiles: [open], sessions: all}
      - {api: memory.recall, projects: [shop], reach: own}
profiles:
  help: {agents: [agent-07], repos: [web]}
  open: {agents: [agent-07], repos: [web]}
`

func TestHowFarMemoryReaches(t *testing.T) {
	m := newMemberRig(t, reachGroups)
	who := func(login string) tailnet.Who { return tailnet.Who{Login: login} }
	told := func(is memoryReach) string {
		if is.Reach != "" && is.None {
			return "none" // bob reads the chats of open, and has no right to memory there
		}
		return is.Reach
	}
	team, own := fleetapi.DeskSession{Name: "team-1"}, fleetapi.DeskSession{Name: "mine"}
	lead := fleetapi.DeskSession{Name: "lead-shop", Label: "lead shop"}
	for _, x := range []struct {
		login string
		admin bool
		s     fleetapi.DeskSession
		want  string
	}{
		{"op@example.net", false, own, "all"},
		{"op@example.net", false, team, "organisation"}, // developers read it
		{"boss@example.net", true, own, "all"},
		{"boss@example.net", true, team, "organisation"},
		{"ada@example.com", false, team, "organisation"},
		{"ADA@example.com", false, team, "organisation"},
		{"ada@example.com", false, own, ""},
		{"bob@example.com", false, lead, "own"},
		{"bob@example.com", false, team, ""},
		{"eve@example.org", false, team, ""},
		{"", false, team, ""},
	} {
		if got := told(m.g.DeskReach(m.g.Of(who(x.login)), x.login, x.admin, nil, x.s)); got != x.want {
			t.Errorf("%s (admin %v) in %s: %q, want %q", x.login, x.admin, x.s.Name, got, x.want)
		}
	}
	for _, x := range []struct{ login, profile, want string }{
		{"op@example.net", "help", "all"}, {"op@example.net", "open", "none"},
		{"ada@example.com", "help", "organisation"}, {"ada@example.com", "open", ""},
		{"bob@example.com", "open", ""}, {"eve@example.org", "help", ""},
	} {
		if got := told(m.g.ChatReach(m.g.Of(who(x.login)), x.login, false, nil, agentchat.Chat{Profile: x.profile})); got != x.want {
			t.Errorf("%s in a chat of %s: %q, want %q", x.login, x.profile, got, x.want)
		}
	}
	// The right is lost with the file, for the next message.
	m.write(`groups: {}`)
	if got := told(m.g.DeskReach(m.g.Of(who("ada@example.com")), "ada@example.com", false, nil, team)); got != "" {
		t.Errorf("after the right was lost: %q", got)
	}
}
