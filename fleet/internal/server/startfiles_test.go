package server

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func newStartFilesRig(t *testing.T, groups string) (*memberRig, *agentchat.Manager, *attachRig) {
	m, man := newAgentChatRig(t)
	r := newAttachRig(t, m.do)
	r.DB = man.DB
	m.api = Handler(WithAccess(WithChatFiles(chatOps{m.f, man}, r.Manager), m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	m.write(groups)
	return m, man, r
}

func startWith(subject, ask, file string) string {
	return fmt.Sprintf(`{"profile":"helpdesk","subject":%q,"text":"look","id":%q,"files":[%q]}`, subject, ask, file)
}

func (m *memberRig) wantFiles(ip, chat string, want ...string) {
	m.t.Helper()
	var ms fleetapi.ChatMessages
	json.Unmarshal(m.do(ip, "GET", chats+"/"+chat+"/messages", "").Body.Bytes(), &ms)
	var got []string
	for _, x := range ms.Messages {
		for _, f := range x.Files {
			got = append(got, f.ID)
		}
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		m.t.Errorf("the files in %s: %v, want %v", chat, got, want)
	}
}

// A phone uploads for the chat it sees: the start that goes on there takes the file.
func TestAStartTakesAFileOfTheChatItJoins(t *testing.T) {
	t.Parallel()
	m, _, r := newStartFilesRig(t, subjectGroups)
	s := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
	id := r.attach(adaIP, s.ID, "the notes")
	for range 2 { // asked again after a lost answer
		if x := m.chat(adaIP, startWith("order:1", "request-2", id)); x.ID != s.ID || !x.Existing {
			t.Errorf("another chat: %+v", x)
		}
	}
	m.wantFiles(adaIP, s.ID, id)
	if f, err := r.DB.File(id); err != nil || !f.Sent || f.Chat != s.ID {
		t.Errorf("%+v %v", f, err)
	}
}

func TestAStartTakesNoOtherFile(t *testing.T) {
	t.Parallel()
	groups := strings.Replace(subjectGroups, "logins: [ada@example.com]", "logins: [ada@example.com, ram@example.com]", 1)
	m, _, r := newStartFilesRig(t, groups)
	one := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
	two := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:2","text":"hello"}`)
	ram := m.chat(ramIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
	for what, file := range map[string]string{
		"another owner's":        r.attach(ramIP, ram.ID, "of ram"),
		"another owner's, loose": r.attach(ramIP, "", "of ram"),
		"of a third chat":        r.attach(adaIP, two.ID, "for two"),
	} {
		if rec := m.do(adaIP, "POST", chats, startWith("order:1", "request-2", file)); rec.Code != 403 {
			t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	// Nor does a start that makes a chat of its own.
	if rec := m.do(adaIP, "POST", chats, startWith("order:3", "request-3", r.attach(adaIP, one.ID, "for one"))); rec.Code != 403 {
		t.Errorf("a new chat: %d %s", rec.Code, rec.Body)
	}
	for ip, id := range map[string]string{adaIP: one.ID, ramIP: ram.ID} {
		m.wantFiles(ip, id)
		if s := m.said(ip, id); s != "hello" {
			t.Errorf("said %q", s)
		}
	}
}

// It joins the chat of another profile, where the count is over both: no file goes along.
func TestAStartTakesNoFileOfAnotherProfilesChat(t *testing.T) {
	t.Parallel()
	groups := strings.Replace(subjectGroups, "profiles: [helpdesk], open: 5, per_subject: 1", "profiles: [helpdesk, other], open: 5, per_subject: 1", 1)
	m, _, r := newStartFilesRig(t, groups)
	s := m.chat(adaIP, `{"profile":"other","subject":"order:1","text":"hello"}`)
	if rec := m.do(adaIP, "POST", chats, startWith("order:1", "request-2", r.attach(adaIP, s.ID, "the notes"))); rec.Code != 403 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	m.wantFiles(adaIP, s.ID)
}

// The chat ends after its file was let through, and before the start is filed.
func TestAStartWhoseChatEndsMeanwhile(t *testing.T) {
	for _, next := range []bool{false, true} { // true: another has begun on the subject by then
		t.Run(fmt.Sprint(next), func(t *testing.T) {
			m, man, r := newStartFilesRig(t, subjectGroups)
			s := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
			id := r.attach(adaIP, s.ID, "the notes")
			var armed atomic.Bool
			var other string
			config := man.Config
			man.Config = func() custom.Config {
				if armed.Load() && calledFrom("forChat") && armed.CompareAndSwap(true, false) {
					if err := man.End(s.ID, time.Now()); err != nil {
						t.Error(err)
					}
					if next {
						other = m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"anew"}`).ID
					}
				}
				return config()
			}
			armed.Store(true)
			rec := m.do(adaIP, "POST", chats, startWith("order:1", "request-2", id))
			if armed.Load() {
				t.Fatal("the chat did not end in between")
			}
			if rec.Code != 403 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
			want := 1
			if next {
				want = 2
				if s := m.said(adaIP, other); s != "anew" {
					t.Errorf("said %q", s)
				}
			}
			if n := len(man.All()); n != want {
				t.Errorf("%d chats, want %d", n, want)
			}
			if f, err := r.DB.File(id); err != nil || f.Sent || f.Chat != s.ID {
				t.Errorf("%+v %v", f, err)
			}
			// Refused is not asked: the same request goes with a file that may.
			if x := m.chat(adaIP, startWith("order:1", "request-2", r.attach(adaIP, "", "the notes"))); x.ID == s.ID {
				t.Errorf("the one that ended: %+v", x)
			}
		})
	}
}

func calledFrom(name string) bool {
	pc := make([]uintptr, 20)
	frames := runtime.CallersFrames(pc[:runtime.Callers(1, pc)])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, "."+name) {
			return true
		}
		if !more {
			return false
		}
	}
}

// The first one had arrived, and its answer was lost: with a file uploaded anew it is another request.
func TestAStartThatArrivedIsNotTakenWithAnotherFile(t *testing.T) {
	t.Parallel()
	m, _, r := newStartFilesRig(t, subjectGroups)
	s := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
	old := r.attach(adaIP, "", "the notes")
	m.chat(adaIP, startWith("order:1", "request-2", old))
	if rec := m.do(adaIP, "POST", chats, startWith("order:1", "request-2", r.attach(adaIP, s.ID, "the notes"))); rec.Code != 409 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	m.wantFiles(adaIP, s.ID, old)
}

// A file that goes along and is named in the words too is there once, so the same start again is the same.
func TestAFileNamedInTheWordsIsThereOnce(t *testing.T) {
	t.Parallel()
	m, _, r := newStartFilesRig(t, subjectGroups)
	s := m.chat(adaIP, `{"profile":"helpdesk","subject":"order:1","text":"hello"}`)
	id := r.attach(adaIP, "", "the notes")
	start := fmt.Sprintf(`{"profile":"helpdesk","subject":"order:1","text":"look at %s","id":"request-2","files":[%q]}`, id, id)
	for range 2 {
		if rec := m.do(adaIP, "POST", chats, start); rec.Code != 200 {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
	m.wantFiles(adaIP, s.ID, id)
	id = r.attach(adaIP, "", "more notes")
	send := fmt.Sprintf(`{"text":"and %s","id":"request-3","files":[%q]}`, id, id)
	for range 2 {
		if rec := m.do(adaIP, "POST", chats+"/"+s.ID+"/messages", send); rec.Code != 200 {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
	var ms fleetapi.ChatMessages
	json.Unmarshal(m.do(adaIP, "GET", chats+"/"+s.ID+"/messages", "").Body.Bytes(), &ms)
	if last := ms.Messages[len(ms.Messages)-1]; len(last.Files) != 1 {
		t.Errorf("the message's files: %+v", last.Files)
	}
}
