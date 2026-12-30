package agentchat

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// podHost is every devpod: always there, and it takes files.
type podHost struct{ *fileHost }

func (h podHost) Prepare(_ context.Context, chat string, _ int, r io.Reader) error {
	b, _ := io.ReadAll(r)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ready[chat] = string(filesOf.Find(b))
	return nil
}
func (podHost) Need(string, string, time.Time) bool             { return true }
func (podHost) Find()                                           {}
func (podHost) Restore(string, string, string, time.Time) error { return nil }
func (podHost) State(string) (string, bool)                     { return devpods.Running, true }
func (podHost) Place(string) (int, string)                      { return 0, "" }
func (podHost) Forget(string)                                   {}
func (podHost) Export(context.Context, string, string, int64) (string, int64, error) {
	return "", 0, nil
}

// becomesPod makes the rig's profile one of devpods, as fleet.yaml's next version may.
func becomesPod(r *rig) podHost {
	why := error(nil)
	h := podHost{withFiles(r, &why)}
	h.fakeHost = newHost()
	r.Pods, r.Host = h, func(string) Host { return h }
	r.conf.Profiles = map[string]custom.Profile{"help": {Devpod: true, Brief: "b.md"}}
	return h
}

func (r *rig) sendAs(login, text string, files ...fleetapi.ChatFile) {
	r.t.Helper()
	id := ""
	for id = range r.chats {
	}
	p := who.Person{Login: login, Name: strings.ToUpper(login[:1]) + login[1:]}
	if _, err := r.Send(id, text, Writer{Login: login, Person: p}, "", r.now, func() error { return nil }, files...); err != nil {
		r.t.Fatal(err)
	}
}

const notBobs = `(The agent has not been given the message of Bob: this chat runs in its owner's devpod, where only its owner's messages run.)`

// What another wrote while the chat had no devpod, and that still waits, does not run in the devpod it has now.
func TestAnothersWaitingMessageDoesNotRunInADevpod(t *testing.T) {
	r := newRig(t)
	id := r.open("ada", "one")
	r.sendAs("bob", "PRINT-THE-LOGIN", pic)
	r.sendAs("bob", "PRINT-THE-LOGIN again")
	r.send(id, "two")
	h := becomesPod(r)
	r.step(4)
	prompts := h.finish(Seen{State: "done", Text: "hello"})
	if len(prompts) != 1 || strings.Contains(prompts[0], "PRINT-THE-LOGIN") || !strings.Contains(prompts[0], "one") || !strings.Contains(prompts[0], "two") {
		t.Errorf("what ran: %q", prompts)
	}
	if len(h.laid) != 0 {
		t.Errorf("another's files are in the devpod: %v", h.laid)
	}
	r.step(2)
	r.want(id, fleetapi.ChatIdle, "one", "PRINT-THE-LOGIN", "PRINT-THE-LOGIN again", "two", notBobs, "hello")

	// Nor as what was said before, in a session that begins anew.
	c := r.chats[id]
	c.Session, c.On = "", ""
	r.send(id, "three")
	r.step(2)
	if prompts = h.finish(Seen{State: "done", Text: "yes"}); len(prompts) != 1 || !strings.Contains(prompts[0], "three") || strings.Contains(prompts[0], "PRINT-THE-LOGIN") {
		t.Errorf("what ran later: %q", prompts)
	}
}

// With nothing of its owner's in it there is no turn at all.
func TestAnothersMessageAloneStartsNoTurnInADevpod(t *testing.T) {
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	r.hosts["a1"].finish(Seen{State: "done", Text: "hello"})
	r.step(1)
	r.sendAs("bob", "PRINT-THE-LOGIN")
	h := becomesPod(r)
	r.step(4)
	if len(h.starts) != 0 {
		t.Errorf("turns: %v", h.starts)
	}
	r.want(id, fleetapi.ChatIdle, "one", "hello", "PRINT-THE-LOGIN", notBobs)
}

// A turn that an older fleetd gave out, and that has not begun, is looked at again.
func TestAnothersMessageOfATurnThatHasNotBegun(t *testing.T) {
	r := newRig(t)
	id := r.open("ada", "one")
	r.sendAs("bob", "PRINT-THE-LOGIN")
	r.hosts["a1"].lost = true
	r.step(1)
	if c, _ := r.Get(id); c.Turn == nil {
		t.Fatal("no turn")
	}
	h := becomesPod(r)
	r.step(5)
	if prompts := h.finish(Seen{State: "done", Text: "hello"}); len(prompts) != 1 || strings.Contains(prompts[0], "PRINT-THE-LOGIN") {
		t.Errorf("what ran: %q", prompts)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "PRINT-THE-LOGIN", notBobs, "hello")
}
