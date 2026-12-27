package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/attach/fakes3"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// slowStore has the store answer nothing until go on is called.
func (r *attachRig) slowStore() (goOn func()) {
	in, gate := make(chan struct{}), make(chan struct{})
	go r.s3.Set(func(*fakes3.Server) { close(in); <-gate })
	<-in
	return func() { close(gate) }
}

// inOrder sends first, whose file is slow, and then second, and is what was told in between and at the end.
func inOrder(t *testing.T, r *attachRig, first, second func() *httptest.ResponseRecorder, begun func() bool, told func() []string) (early, all []string) {
	t.Helper()
	goOn := r.slowStore()
	codes := make(chan string, 2)
	send := func(f func() *httptest.ResponseRecorder) {
		rec := f()
		codes <- fmt.Sprintf("%d %s", rec.Code, rec.Body)
	}
	go send(first)
	for end := time.Now().Add(10 * time.Second); !begun(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			goOn()
			t.Fatal("the first never began")
		}
	}
	time.Sleep(200 * time.Millisecond) // it is at its file
	go send(second)
	time.Sleep(500 * time.Millisecond)
	early = told()
	goOn()
	for range 2 {
		select {
		case c := <-codes:
			if !strings.HasPrefix(c, "200 ") {
				t.Errorf("answered %s", c)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("no answer")
		}
	}
	return early, told()
}

func wantOrder(t *testing.T, early, all []string) {
	t.Helper()
	at := func(s string) int {
		return slices.IndexFunc(all, func(x string) bool { return strings.Contains(x, s) })
	}
	if a, b := at("the first words"), at("the second words"); len(early) != 0 || a < 0 || b < a {
		t.Errorf("told while the first waited for its file: %q; at the end: %q", early, all)
	}
}

// sayings are all that was said to the chat rig's sessions, what was said last at the end.
func sayings(c *chatRig) func() []string {
	return func() (out []string) {
		c.f.mu.Lock()
		defer c.f.mu.Unlock()
		for text := range c.f.sent {
			if text != c.f.said {
				out = append(out, text)
			}
		}
		if c.f.said != "" {
			out = append(out, c.f.said)
		}
		return out
	}
}

func TestReview2AMessageToASessionWaitsForTheOneBefore(t *testing.T) {
	c := newChatRig(t)
	r := c.files(t)
	id := r.attach(outIP, "chat-out", "the notes")
	early, all := inOrder(t, r,
		func() *httptest.ResponseRecorder {
			return c.do(outIP, "POST", chats+"/chat-out/messages", send("the first words", id))
		},
		func() *httptest.ResponseRecorder {
			return c.do(outIP, "POST", chats+"/chat-out/messages", send("the second words"))
		},
		func() bool { return true }, sayings(c))
	wantOrder(t, early, all)
}

// A new session is in everybody's list while its first message still waits for its file.
func TestReview2AMessageToANewSessionWaitsForItsFirst(t *testing.T) {
	c := newChatRig(t)
	r := c.files(t)
	id := r.attach(outIP, "", "the notes")
	made := func() (name string) {
		c.f.mu.Lock()
		defer c.f.mu.Unlock()
		if n := len(c.f.made); n > 0 {
			name = c.f.made[n-1].Name
		}
		return name
	}
	early, all := inOrder(t, r,
		func() *httptest.ResponseRecorder {
			return c.do(outIP, "POST", chats, fmt.Sprintf(`{"dir":%q,"text":"the first words","files":[%q]}`, c.root, id))
		},
		func() *httptest.ResponseRecorder {
			return c.do(outIP, "POST", chats+"/"+made()+"/messages", send("the second words"))
		},
		func() bool { return made() != "" }, sayings(c))
	wantOrder(t, early, all)
}

// The same for a word to an agent about its task.
func TestReview2AWordToAnAgentWaitsForTheOneBefore(t *testing.T) {
	m, f := newWatchRig(t)
	r := newAttachRig(t, m.do)
	m.api = Handler(WithAccess(WithChatFiles(f, r.Manager), m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	f.at("agent-01:2", "20261227-one", "s1", "working")
	seen := watchHeadOf(t, m, opIP, slot2).Session
	id := r.attach(opIP, "agent-01:2", "the notes")
	steer := func(text, ask string, files ...string) func() *httptest.ResponseRecorder {
		b, _ := json.Marshal(fleetapi.AgentSteer{Text: text, Request: ask, Seen: seen, Files: files})
		return func() *httptest.ResponseRecorder { return m.do(opIP, "POST", slot2+"/messages", string(b)) }
	}
	early, all := inOrder(t, r, steer("the first words", "request-1", id), steer("the second words", "request-2"), func() bool { return true },
		func() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.told) })
	wantOrder(t, early, all)
}
