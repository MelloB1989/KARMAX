package agentchat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// laidOut keeps what was last laid out for a chat.
type laidOut struct {
	*fakeHost
	files string
}

func (h *laidOut) Prepare(ctx context.Context, chat string, uid int, r io.Reader) error {
	b, _ := io.ReadAll(r)
	h.files = string(b)
	return h.fakeHost.Prepare(ctx, chat, uid, bytes.NewReader(b))
}

func TestAChatSpeaksAsThePersona(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	h := &laidOut{fakeHost: r.hosts["a1"]}
	r.Host = func(a string) Host {
		if a == "a1" {
			return h
		}
		return nil
	}
	text, bad := "Speak as Robin.", error(nil)
	r.Persona = func() (string, error) { return text, bad }
	id := r.open("ada", "one")
	// turn runs the chat's next turn, and says what it resumed and was prompted.
	turn := func(seen Seen) (prev, prompt string) {
		t.Helper()
		r.step(1)
		c, _ := r.Get(id)
		if c.Turn == nil {
			t.Fatal("no turn runs")
		}
		prev = c.Turn.Prev
		prompt = strings.Join(h.finish(seen), "")
		r.step(1)
		return prev, prompt
	}
	turn(ok("first"))
	at, brief := strings.Index(h.files, "Speak as Robin."), strings.Index(h.files, "Answer kindly")
	if at < 0 || brief < at {
		t.Errorf("the persona at %d, the brief at %d", at, brief)
	}
	r.send(id, "two")
	if prev, _ := turn(ok("second")); prev == "" {
		t.Error("the same persona, and the session does not go on")
	}
	text = "Speak as Wren."
	r.send(id, "three")
	prev, prompt := turn(ok("third"))
	if prev != "" || !strings.Contains(h.files, "Wren") || strings.Contains(h.files, "Robin") {
		t.Errorf("a changed persona: resumes %q", prev)
	}
	if !strings.Contains(prompt, "second") {
		t.Errorf("the new session is not told what was said: %q", prompt)
	}
	r.send(id, "four")
	if prev, _ := turn(ok("fourth")); prev == "" {
		t.Error("the changed persona's session does not go on")
	}
	no, p := false, r.conf.Profiles["help"]
	p.Persona = &no
	r.conf.Profiles["help"] = p
	r.send(id, "five")
	turn(ok("fifth"))
	if strings.Contains(h.files, "Speak as") {
		t.Error("a profile with persona: false is given it")
	}
	p.Persona = nil
	r.conf.Profiles["help"] = p
	text, bad = "", errors.New("gone")
	r.send(id, "six")
	turn(ok("sixth"))
	if _, said, _ := r.Status(id); strings.Contains(h.files, "Speak as") {
		t.Errorf("a persona that cannot be read: %v", said)
	}
}
