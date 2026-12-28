package server

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

func TestAChatsMemoryGoesByTheWritersRight(t *testing.T) {
	r := newMemoryRig(t)
	m := ChatMemory{Groups: r.m.g, Ask: r.Ask, Admin: func(c agentchat.Chat) bool { return c.Device == "dev" }}
	help, open := agentchat.Chat{Profile: "help", Owner: "ada@example.com"}, agentchat.Chat{Profile: "open", Owner: "op@example.net"}
	for _, x := range []struct {
		name  string
		c     agentchat.Chat
		login string
		want  string
	}{
		{"the owner", help, "ada@example.com", "ada@example.com organisation false false"},
		{"in other letters", help, "ADA@Example.com", "ada@example.com organisation false false"},
		{"others read along", open, "op@example.net", "op@example.net all true true"},
		{"a reader who writes in it", open, "bob@example.com", ""},
		{"nobody", help, "", ""},
		{"a stranger", help, "eve@example.org", ""},
		{"an admin's chat", agentchat.Chat{Profile: "help", Owner: "boss@example.net", Admin: true, Device: "dev"}, "boss@example.net", "boss@example.net all false false"},
		{"a device that is no admin's now", agentchat.Chat{Profile: "help", Owner: "boss@example.net", Admin: true, Device: "old"}, "boss@example.net", ""},
		{"somebody else in an admin's chat", agentchat.Chat{Profile: "help", Owner: "boss@example.net", Admin: true, Device: "dev"}, "eve@example.org", ""},
	} {
		by := who.Person{Login: x.login, Email: "ada@example.com"} // an email gives nothing
		if got := m.Reach(x.c, by); got != x.want {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
		n := len(r.asked)
		got, err := m.Notes(context.Background(), x.c, by, "Kestrel", false)
		if x.c.Profile == "open" && x.want != "" { // bob reads it, who has no right to memory there
			x.c.Told = x.want
			again, _ := m.Notes(context.Background(), x.c, by, "Kestrel", false)
			found, _ := m.Notes(context.Background(), x.c, by, "Kestrel", true)
			if strings.TrimSpace(got) != noneHere || again != "" || found != got || len(r.asked) != n {
				t.Errorf("%s: %q, then %q, a search %q", x.name, got, again, found)
			}
			continue
		}
		if (x.want == "") != (err != nil) || x.want == "" && (len(r.asked) != n || got != "") || x.want != "" && !strings.Contains(got, "Kestrel.") {
			t.Errorf("%s: %q %v", x.name, got, err)
		}
	}
}

// An admin who may read along has all of memory: only what is the writer's alone is left out.
func TestAnAdminWhoReadsAChat(t *testing.T) {
	r := newMemoryRig(t)
	for admin, none := range map[bool]bool{false: true, true: false} {
		m := ChatMemory{Groups: r.m.g, Admins: func(l string) bool { return admin && l == "bob@example.com" }}
		is := m.reach(agentchat.Chat{Profile: "open", Owner: "op@example.net"}, who.Person{Login: "op@example.net"})
		if is.None != none || !is.Along || is.Reach != reachAll {
			t.Errorf("bob an admin %v: %+v", admin, is)
		}
	}
}
