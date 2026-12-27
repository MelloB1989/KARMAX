package server

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const subjectGroups = `groups:
  developers:
    logins: [ada@example.com]
    allow: [{api: agents.chat, profiles: [helpdesk], open: 5, per_subject: 1}]
  readers:
    domain: example.org
    allow:
      - {api: agents.chat, profiles: [helpdesk], open: 5, per_subject: 1}
      - {api: agents.chat, profiles: [helpdesk, other], open: 5, per_subject: 2}
profiles:
  helpdesk: {agents: ["agent-0*"], trusted: true}
  other: {agents: [agent-07], trusted: true}
`

func (m *memberRig) said(ip, id string) string {
	m.t.Helper()
	var ms fleetapi.ChatMessages
	json.Unmarshal(m.do(ip, "GET", chats+"/"+id+"/messages", "").Body.Bytes(), &ms)
	var out []string
	for _, x := range ms.Messages {
		out = append(out, x.Text)
	}
	return strings.Join(out, "|")
}

func TestOneChatOnASubject(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	m.write(subjectGroups)
	one := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:17","text":"one","id":"request-1"}`)
	if one.Existing || one.Subject != "order:17" {
		t.Errorf("made %+v", one)
	}
	// Another start is that chat, and its first text is said there once.
	for range 2 {
		if x := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:17","text":"two","id":"request-2"}`); x.ID != one.ID || !x.Existing {
			t.Errorf("a second start: %+v", x)
		}
	}
	if x := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:17","text":"one","id":"request-1"}`); x.ID != one.ID || x.Existing {
		t.Errorf("the first one, sent again: %+v", x)
	}
	if x := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:17"}`); x.ID != one.ID || !x.Existing {
		t.Errorf("without a text: %+v", x)
	}
	if s := m.said(adaIP, one.ID); s != "one|two" {
		t.Errorf("said %q", s)
	}
	m.codes(adaIP, map[string]int{"GET " + chats + "?subject=Bad": 400})
	for _, bad := range []string{"Order", "-x", "", "a b", strings.Repeat("x", 81)} {
		if rec := m.do(adaIP, "PATCH", chats+"/"+one.ID, `{"subject":"`+bad+`"}`); rec.Code != 400 {
			t.Errorf("subject %q: %d", bad, rec.Code)
		}
	}
	if rec := m.do(adaIP, "POST", chats, `{"profile":"helpdesk","subject":"A"}`); rec.Code != 400 {
		t.Errorf("a bad one at the start: %d", rec.Code)
	}

	// One without a subject is one too, until it gets one: once, and none that is taken.
	free := m.chat(adaIP, `{"profile":"helpdesk"}`)
	if x := m.chat(adaIP, `{"profile":"helpdesk"}`); x.ID != free.ID || !x.Existing {
		t.Errorf("a second without: %+v", x)
	}
	patch := func(ip, id, subject string, code int) string {
		t.Helper()
		rec := m.do(ip, "PATCH", chats+"/"+id, `{"subject":"`+subject+`"}`)
		if rec.Code != code {
			t.Errorf("%s of %s: %d, want %d: %s", subject, id, rec.Code, code, rec.Body)
		}
		return rec.Body.String()
	}
	if s := patch(adaIP, free.ID, "order:17", 409); !strings.Contains(s, one.ID) {
		t.Errorf("it names none: %s", s)
	}
	patch(bobIP, free.ID, "order:18", 404)
	patch(opIP, free.ID, "order:18", 403)
	patch(adaIP, free.ID, "order:18", 200)
	patch(adaIP, free.ID, "order:18", 200)
	patch(adaIP, free.ID, "order:19", 409)
	if x := m.chat(adaIP, `{"profile":"helpdesk"}`); x.Existing {
		t.Error("the one without a subject has one now")
	}
	list := func(ip, subject string) (n int) {
		var l fleetapi.ChatList
		json.Unmarshal(m.do(ip, "GET", chats+"?subject="+subject, "").Body.Bytes(), &l)
		for _, x := range l.Sessions {
			if subject != "none" && x.Subject != subject {
				t.Errorf("listed %+v", x)
			}
		}
		return len(l.Sessions)
	}
	if a, b, c, d := list(adaIP, "order:18"), list(adaIP, "none"), list(adaIP, "other"), list(bobIP, "order:18"); a != 1 || b != 1 || c != 0 || d != 0 {
		t.Errorf("listed %d %d %d %d", a, b, c, d)
	}

	// Asleep it still counts, and wakes; ended it does not.
	for range 200 {
		if man.Step(t.Context(), time.Now().Add(100*time.Hour)); m.statusOf(adaIP, free.ID) == fleetapi.ChatAsleep {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := m.statusOf(adaIP, free.ID); s != fleetapi.ChatAsleep {
		t.Fatalf("it is %s", s)
	}
	if x := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:18","text":"hello"}`); x.ID != free.ID || !x.Existing || x.Status == fleetapi.ChatAsleep {
		t.Errorf("a start on the subject of a sleeping one: %+v", x)
	}
	m.codes(adaIP, map[string]int{"DELETE " + chats + "/" + free.ID: 200})
	if x := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:18"}`); x.Existing {
		t.Error("the one that is there has ended")
	}
}

func (m *memberRig) statusOf(ip, id string) string {
	var s fleetapi.ChatSession
	json.Unmarshal(m.do(ip, "GET", chats+"/"+id, "").Body.Bytes(), &s)
	return s.Status
}

func TestTheMostGenerousCountOfASubject(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	m.write(subjectGroups)
	a := m.chat(bobIP, `{"profile":"helpdesk","subject":"x"}`)
	b := m.chat(bobIP, `{"profile":"helpdesk","subject":"x"}`)
	if a.ID == b.ID || b.Existing {
		t.Errorf("two may be: %+v", b)
	}
	if rec := m.do(bobIP, "POST", chats, `{"profile":"helpdesk","subject":"x","text":"t"}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), a.ID) || !strings.Contains(rec.Body.String(), b.ID) {
		t.Errorf("a third: %d %s", rec.Code, rec.Body)
	}
	if x := m.chat(adaIP, `{"profile":"helpdesk","subject":"x"}`); x.Existing || x.ID == a.ID {
		t.Errorf("another person's counts: %+v", x)
	}
	if rec := m.do(adaIP, "GET", "/v1/whoami?detail=1", ""); !strings.Contains(rec.Body.String(), "per_subject: 1") {
		t.Errorf("whoami: %s", rec.Body)
	}
	if rec := m.do(opIP, "GET", "/v1/access/explain?login=ada@example.com", ""); !strings.Contains(rec.Body.String(), "per_subject: 1") {
		t.Errorf("explain: %s", rec.Body)
	}
}

func TestTwoStartsAtOnceAreOneChat(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	m.write(subjectGroups)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { m.do(adaIP, "POST", chats, `{"profile":"helpdesk","subject":"x"}`) })
	}
	wg.Wait()
	if n := len(man.All()); n != 1 {
		t.Errorf("%d chats", n)
	}
}

// An admin whom an entry names has its count too; without one, none.
func TestAnAdminsCountOfASubject(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	m.write(subjectGroups)
	a := m.chat(opIP, `{"profile":"helpdesk"}`)
	if b := m.chat(opIP, `{"profile":"helpdesk"}`); b.Existing || a.ID == b.ID {
		t.Errorf("no entry names them: %+v", b)
	}
	m.write(strings.Replace(subjectGroups, "logins: [ada@example.com]", "logins: [ada@example.com, "+a.Owner+"]", 1))
	if b := m.chat(opIP, `{"profile":"helpdesk","subject":"x"}`); b.Existing {
		t.Errorf("the first on it: %+v", b)
	}
	if b := m.chat(opIP, `{"profile":"helpdesk","subject":"x"}`); !b.Existing {
		t.Errorf("an entry names them: %+v", b)
	}
	if b := m.chat(opIP, `{"profile":"other","subject":"x"}`); b.Existing {
		t.Errorf("no entry of theirs has this profile: %+v", b)
	}
}

func TestPerSubjectIsChecked(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"{api: agents.chat, profiles: [helpdesk], per_subject: 0}", "{api: agents.view, per_subject: 1}"} {
		m := newMemberRig(t, strings.Replace(subjectGroups, "{api: agents.chat, profiles: [helpdesk], open: 5, per_subject: 1}", bad, 1))
		if w := m.g.Warning(); !strings.Contains(w, "per_subject") {
			t.Errorf("%s: %q", bad, w)
		}
	}
}
