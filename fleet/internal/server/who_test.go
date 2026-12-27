package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Each message of a chat with an agent is filed with its writer, whom people: may name, and given back with them.
func TestAnAgentChatKeepsWhoWrote(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	m.write("people:\n  Ada@example.com: {name: Ada Example}\n  op@example.com: {name: Op Example, email: op@example.org}\n" + chatGroups)
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"one"}`)
	for _, ip := range []string{adaIP, opIP} {
		if rec := m.do(ip, "POST", chats+"/"+s.ID+"/messages", `{"text":"two"}`); rec.Code != 200 {
			t.Fatalf("%s: %d %s", ip, rec.Code, rec.Body)
		}
	}
	ms, _, err := man.Messages(s.ID, 0)
	if err != nil || len(ms) != 3 {
		t.Fatalf("%v %+v", err, ms)
	}
	for i, want := range []string{"From: Ada Example <ada@example.com> (group ", "From: Ada Example <ada@example.com> (group ", "From: Op Example <op@example.org> (operator, app)"} {
		if ms[i].By == nil || !strings.HasPrefix(ms[i].By.Line(), want) {
			t.Errorf("message %d: %+v", i, ms[i].By)
		}
	}
	var got fleetapi.ChatMessages
	rec := m.do(adaIP, "GET", chats+"/"+s.ID+"/messages", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Messages) != 3 || got.Messages[2].Text != "two" || got.Messages[2].By == nil || *got.Messages[2].By != (fleetapi.ChatBy{Name: "Op Example", Email: "op@example.org"}) {
		t.Errorf("%v %s", err, rec.Body)
	}
}
