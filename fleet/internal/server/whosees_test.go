package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Who sees what: an operator, two developers, somebody unknown and somebody
// whose right was lost, over the wire to a stand-in for KARMAX that has a
// private, a shared and each person's own note, and tells what KARMAX's own
// tests say it tells (internal/memory/person_test.go).
func TestWhoSeesWhat(t *testing.T) {
	const groups = `groups:
  operators:
    logins: [op@example.net]
    allow: [{api: desk.send, sessions: ["*"]}, {api: memory.recall, sessions: ["*"], profiles: ["*"], reach: all}]
  developers:
    logins: [ada@example.com, bob@example.com]
    allow: [{api: desk.send, sessions: ["team-*"]}, {api: agents.chat, profiles: [help]}, {api: memory.recall, sessions: ["team-*", solo, lea], profiles: [help, read], reach: organisation}]
  leaver:
    logins: [lea@example.com]
    allow: [{api: desk.send, sessions: [lea]}, {api: agents.chat, profiles: [help]}, {api: agents.chat, profiles: [read], sessions: all}]
profiles:
  help: {agents: [agent-07], repos: [web]}
  read: {agents: [agent-07], repos: [web]}
`
	own := map[string]string{"ada@example.com": "ADA", "bob@example.com": "BOB", "op@example.net": "OP", "lea@example.com": "LEA"}
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		var in struct {
			Query string
			Asker outbound.MemoryAsker
		}
		json.NewDecoder(r.Body).Decode(&in)
		out := outbound.PersonNotes{Applied: true}
		add := func(yes bool, text string) {
			if yes && (!strings.Contains(in.Query, "Merlin") || text == "PRIVATE") {
				out.Notes = append(out.Notes, outbound.PersonNote{Content: text, Score: 1})
			}
		}
		add(in.Asker.Reach == "all", "PRIVATE")
		add(in.Asker.Reach != "own", "SHARED")
		add(!in.Asker.WithoutOwn && own[in.Asker.Login] != "", own[in.Asker.Login])
		json.NewEncoder(w).Encode(out)
	}))
	defer s.Close()
	sees := func(text string) string {
		var out []string
		for _, w := range []string{"PRIVATE", "SHARED", "ADA", "BOB", "OP", "LEA"} {
			if strings.Contains(text, w) {
				out = append(out, w)
			}
		}
		return strings.Join(out, " ")
	}
	r := newMemoryRig(t)
	r.m.write(groups)
	r.Ask = outbound.Karmax{APIURL: s.URL}.RecallFor
	r.Session = func(_ context.Context, n string) (fleetapi.DeskSession, bool) {
		return fleetapi.DeskSession{Name: n}, true
	}
	chats := ChatMemory{Groups: r.m.g, Ask: r.Ask}
	for _, x := range []struct{ login, session, hook, search, chat string }{
		{"op@example.net", "mine", "PRIVATE SHARED OP", "PRIVATE SHARED OP", "PRIVATE SHARED OP"},
		{"op@example.net", "team-1", "SHARED", "SHARED", "PRIVATE SHARED OP"}, // nobody reads along in the chats of help
		{"ada@example.com", "team-1", "SHARED", "SHARED", "SHARED ADA"},
		{"bob@example.com", "team-1", "SHARED", "SHARED", "SHARED BOB"},
		{"ada@example.com", "mine", "", "", "SHARED ADA"},
		{"eve@example.org", "team-1", "", "", ""},
		{"ada@example.com", "solo", "SHARED", "SHARED", "SHARED ADA"}, // only operators read along, whose reach is all
		// lea reads along, who has no right to memory: nobody gets any.
		{"op@example.net", "lea", "", "", "PRIVATE SHARED OP"},
		{"ada@example.com", "lea", "", "", "SHARED ADA"},
		{"lea@example.com", "lea", "", "", ""},
	} {
		r.writes(r.by(x.login), x.session, "What is Kestrel?")
		if got := sees(r.hook(x.session, "What is Kestrel?", false)); got != x.hook {
			t.Errorf("%s in %s, beside the message: %q, want %q", x.login, x.session, got, x.hook)
		}
		if got := sees(r.hook(x.session, "Kestrel", true)); got != x.search {
			t.Errorf("%s in %s, by a search: %q, want %q", x.login, x.session, got, x.search)
		}
		c := agentchat.Chat{Profile: "help", Owner: x.login}
		got, _ := chats.Notes(t.Context(), c, who.Person{Login: x.login}, "Kestrel", false)
		if sees(got) != x.chat {
			t.Errorf("%s in a chat: %q, want %q", x.login, sees(got), x.chat)
		}
	}
	c := agentchat.Chat{Profile: "read", Owner: "ada@example.com"}
	if got, err := chats.Notes(t.Context(), c, who.Person{Login: "ada@example.com"}, "Kestrel", true); err != nil || strings.TrimSpace(got) != noneHere {
		t.Errorf("in a chat that lea reads: %q, %v", got, err)
	}
	// Words that only a private note has read as words that nothing has.
	r.writes(r.by("ada@example.com"), "team-1", "one")
	r.hook("team-1", "one", false)
	if a, b := r.hook("team-1", "Merlin", true), "Nothing in memory fits.\n"+leftOut+"\n"; a != b {
		t.Errorf("a word of a private note: %q", a)
	}
	n := asked
	if r.hook("team-1", "typed by nobody known", false); asked != n {
		t.Error("KARMAX was asked for nobody")
	}
}
