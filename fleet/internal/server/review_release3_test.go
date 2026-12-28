package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// fileToAgent is a word of the operator's with a file, sent to a watched agent and in its transcript as fleetd's own.
func fileToAgent(t *testing.T, name string) (m *memberRig, r *attachRig, id string) {
	t.Helper()
	m, f := newWatchRig(t)
	r = newAttachRig(t, m.do)
	m.api = Handler(WithAccess(WithChatFiles(f, r.Manager), m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	f.at("agent-01:2", "20261227-one", "s1", "working")
	id = r.named(opIP, "agent-01:2", name)
	b, _ := json.Marshal(fleetapi.AgentSteer{Text: "look at this", Request: "request-1", Seen: watchHeadOf(t, m, opIP, slot2).Session, Files: []string{id}})
	r.code(200, opIP, "POST", slot2+"/messages", string(b))
	f.mu.Lock()
	told := f.told[len(f.told)-1]
	whole := who.Person{Name: "Op Example", Email: "op@example.com", Login: "op@example.com"}.Sign(strings.SplitN(told, "|", 3)[2])
	f.wrote = map[string]string{"op@example.com\n" + whole: whole}
	f.mu.Unlock()
	f.box.say("s1", jl(map[string]any{"type": "user", "uuid": "w1", "isMeta": true, "timestamp": "2026-12-27T10:01:00Z",
		"origin":  map[string]any{"kind": "peer", "body": "[relayed from op@example.com — reply with: fleetctl tell x \"<text>\"]\n\n" + whole},
		"message": map[string]any{"role": "user", "content": whole}}))
	return m, r, id
}

// Who watches an agent sees the name of who wrote, and not the address: the file's name must not tell it either.
func TestReview3AFilesNameHidesTheAddressAsTheWordsDo(t *testing.T) {
	m, _, id := fileToAgent(t, "op@example.com notes.txt")
	for _, c := range []struct {
		ip     string
		emails bool
	}{{opIP, true}, {bobIP, false}} {
		for _, q := range []string{"", "?last=9"} {
			l, body := readOf(t, m, c.ip, slot2+"/messages"+q)
			for end := time.Now().Add(10 * time.Second); len(l.Messages) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				l, body = readOf(t, m, c.ip, slot2+"/messages"+q) // it is read as it comes
			}
			if len(l.Messages) != 1 || l.Messages[0].By == nil || l.Messages[0].By.Name != "Op Example" || len(l.Messages[0].Files) != 1 || l.Messages[0].Files[0].ID != id || strings.TrimSpace(l.Messages[0].Text) != "look at this" {
				t.Fatalf("%s %q: %s", c.ip, q, body)
			}
			if strings.Contains(body, "op@example.com") != c.emails {
				t.Errorf("%s %q: the address shown, want %v: %s", c.ip, q, c.emails, body)
			}
		}
	}
}

// Nor may the list of an agent's files, or one of them, say whose address the messages hide.
func TestReview3TheFilesOfAnAgentHideTheirOwnersAddress(t *testing.T) {
	_, r, id := fileToAgent(t, "notes.txt")
	for _, path := range []string{"/v1/files?chat=agent-01:2", "/v1/files/" + id} {
		if b := r.code(200, opIP, "GET", path, ""); !strings.Contains(b, "op@example.com") {
			t.Errorf("an admin and the owner: %s", b)
		}
		if b := r.code(200, bobIP, "GET", path, ""); !strings.Contains(b, id) || strings.Contains(b, "op@example.com") {
			t.Errorf("a watcher is told the owner's address: %s", b)
		}
	}
}

// A file is no way around the reader's rights: who does not watch the agent gets neither the words nor the file.
func TestReview3WhoDoesNotWatchGetsNoFile(t *testing.T) {
	m, r, id := fileToAgent(t, "notes.txt")
	for _, ip := range []string{ramIP, eveIP, outIP} {
		for _, path := range []string{slot2 + "/messages", "/v1/files?chat=agent-01:2", "/v1/files/" + id} {
			if rec := m.do(ip, "GET", path, ""); rec.Code < 400 || strings.Contains(rec.Body.String(), "look at this") || strings.Contains(rec.Body.String(), "notes.txt") {
				t.Errorf("%s %s: %d %s", ip, path, rec.Code, rec.Body)
			}
		}
	}
	// A link to a file is for who asked: no cache keeps it.
	if rec := r.do(opIP, "GET", "/v1/files/"+id, ""); rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a link that a cache may keep: %v", rec.Header())
	}
}

// A start that goes on in the chat on its subject brings its writer and its files with it.
func TestReview3AStartThatJoinsBringsItsFile(t *testing.T) {
	m, man := newAgentChatRig(t)
	r := newAttachRig(t, m.do)
	r.DB = man.DB
	m.api = Handler(WithAccess(WithChatFiles(chatOps{m.f, man}, r.Manager), m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	m.write(subjectGroups)
	s := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
	id := r.attach(adaIP, "", "the notes")
	body := fmt.Sprintf(`{"profile":"helpdesk","subject":"order:1","id":"request-2","files":[%q]}`, id)
	for range 2 { // asked again after a lost answer
		if x := m.chat(adaIP, body); x.ID != s.ID || !x.Existing {
			t.Errorf("another chat: %+v", x)
		}
	}
	var ms fleetapi.ChatMessages
	json.Unmarshal([]byte(r.code(200, adaIP, "GET", chats+"/"+s.ID+"/messages", "")), &ms)
	if n := len(ms.Messages); n != 2 || len(ms.Messages[1].Files) != 1 || ms.Messages[1].By == nil {
		t.Errorf("%+v", ms.Messages)
	}
	if f, err := r.DB.File(id); err != nil || !f.Sent || f.Chat != s.ID {
		t.Errorf("%+v %v", f, err)
	}
}
