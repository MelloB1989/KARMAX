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
		{"the owner", help, "ada@example.com", "ada@example.com organisation false"},
		{"in other letters", help, "ADA@Example.com", "ada@example.com organisation false"},
		{"others read along", open, "op@example.net", "op@example.net organisation true"},
		{"a reader who writes in it", open, "bob@example.com", ""},
		{"nobody", help, "", ""},
		{"a stranger", help, "eve@example.org", ""},
		{"an admin's chat", agentchat.Chat{Profile: "help", Owner: "boss@example.net", Admin: true, Device: "dev"}, "boss@example.net", "boss@example.net all false"},
		{"a device that is no admin's now", agentchat.Chat{Profile: "help", Owner: "boss@example.net", Admin: true, Device: "old"}, "boss@example.net", ""},
		{"somebody else in an admin's chat", agentchat.Chat{Profile: "help", Owner: "boss@example.net", Admin: true, Device: "dev"}, "eve@example.org", ""},
	} {
		by := who.Person{Login: x.login, Email: "ada@example.com"} // an email gives nothing
		if got := m.Reach(x.c, by); got != x.want {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
		n := len(r.asked)
		got, err := m.Notes(context.Background(), x.c, by, "Kestrel", false)
		if (x.want == "") != (err != nil) || x.want == "" && (len(r.asked) != n || got != "") || x.want != "" && !strings.Contains(got, "Kestrel.") {
			t.Errorf("%s: %q %v", x.name, got, err)
		}
	}
}
