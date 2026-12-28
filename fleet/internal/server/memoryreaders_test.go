package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// people has these sessions on the rig's desk.
func (r *memoryRig) people(all ...fleetapi.DeskSession) {
	r.Sessions = func(context.Context) ([]fleetapi.DeskSession, error) { return all, nil }
	r.Session = func(_ context.Context, n string) (fleetapi.DeskSession, bool) {
		for _, s := range all {
			if s.Name == n {
				return s, true
			}
		}
		return fleetapi.DeskSession{}, false
	}
	r.Operator = func(s fleetapi.DeskSession) bool { return s.Owner == "op@example.net" }
}

// What a person's message draws on, by who else may read the session it is in.
func TestWhoReadsASession(t *testing.T) {
	const ada, op, bob = "ada@example.com", "op@example.net", "bob@example.com"
	mine := fleetapi.DeskSession{Name: "mine", User: "people", Owner: op}
	with := func(s ...fleetapi.DeskSession) []fleetapi.DeskSession {
		return append([]fleetapi.DeskSession{mine}, s...)
	}
	for _, x := range []struct {
		name  string
		all   []fleetapi.DeskSession
		reach string
		own   bool
	}{
		{"alone in a session of their own", with(), "all", true},
		{"their other session", with(fleetapi.DeskSession{Name: "b", User: "people", Owner: "OP@example.net"}), "all", true},
		{"somebody else's, of another OS user", with(fleetapi.DeskSession{Name: "b", User: "ada", Owner: ada}), "all", true},
		{"somebody else's, of the same OS user", with(fleetapi.DeskSession{Name: "b", User: "people", Owner: ada}), "organisation", false},
		{"one of the desk's own beside an operator's", with(fleetapi.DeskSession{Name: "b", User: "people"}), "all", true},
		{"in another's session", []fleetapi.DeskSession{{Name: "mine", User: "ada", Owner: ada}}, "organisation", false},
		{"in one whose owner only looks like them", []fleetapi.DeskSession{{Name: "mine", User: "x", Owner: "\u043fp@example.net"}}, "organisation", false},
		{"in one of the desk's own", []fleetapi.DeskSession{{Name: "mine"}}, "all", true},
		{"in one of the desk's own, beside a developer's", []fleetapi.DeskSession{{Name: "mine"}, {Name: "b", Owner: bob}}, "organisation", false},
		{"in one of the desk's own, beside an operator's", []fleetapi.DeskSession{{Name: "mine"}, {Name: "b", Owner: op}}, "all", true},
	} {
		r := newMemoryRig(t)
		r.people(x.all...)
		r.Keep = func(context.Context, outbound.MemoryAsker, string, string) error { return nil }
		r.writes(r.by(op), "mine", "one")
		beside := r.hook("mine", "one", false)
		for i := range 2 {
			if a := r.last(); len(r.asked) != i+1 || a.Reach != x.reach || a.WithoutOwn == x.own {
				t.Errorf("%s, search %v: asked %+v", x.name, i == 1, r.asked)
			}
			if i == 0 {
				if found := r.hook("mine", "Kestrel", true); strings.Contains(beside, leftOut) || strings.Contains(found, leftOut) == x.own || !strings.Contains(found, "Kestrel.") {
					t.Errorf("%s: beside it %q, found %q", x.name, beside, found)
				}
			}
		}
	}
	r := newMemoryRig(t)
	r.people(mine)
	for name, all := range map[string]func(context.Context) ([]fleetapi.DeskSession, error){
		"not known": nil, "the desk is away": func(context.Context) ([]fleetapi.DeskSession, error) { return nil, errors.New("away") }} {
		r.Sessions = all
		r.writes(r.by(op), "mine", "one")
		if r.hook("mine", "one", false); r.last().Reach != "organisation" || !r.last().WithoutOwn {
			t.Errorf("who shares the OS user is %s: asked %+v", name, r.last())
		}
	}
}

// Where two owners share an OS user, the other's programs could write in a person's own memory in their name.
func TestNothingIsKeptWhereTheOSUserIsShared(t *testing.T) {
	r := newMemoryRig(t)
	kept := 0
	r.Keep = func(context.Context, outbound.MemoryAsker, string, string) error { kept++; return nil }
	mine := fleetapi.DeskSession{Name: "team-1", User: "people", Owner: "ada@example.com"}
	r.people(mine, fleetapi.DeskSession{Name: "b", User: "people", Owner: "bob@example.com"})
	r.writes(r.by("ada@example.com"), "team-1", "one")
	r.hook("team-1", "one", false)
	if got := r.files(t.Context(), "team-1", doKeep, "x"); kept != 0 || !strings.Contains(got, "a chat of your own") {
		t.Errorf("kept %d: %q", kept, got)
	}
	r.people(mine)
	if got := r.files(t.Context(), "team-1", doKeep, "x"); kept != 1 {
		t.Errorf("alone: %q", got)
	}
}

func TestADevelopersSessionAsFleetdsUserHasNoMemory(t *testing.T) {
	r := newMemoryRig(t)
	for owner, has := range map[string]bool{"ada@example.com": false, "op@example.net": true, "": true} {
		r.people(fleetapi.DeskSession{Name: "team-1", Owner: owner})
		n := len(r.asked)
		r.writes(r.by("ada@example.com"), "team-1", "one")
		for _, search := range []bool{false, true} {
			if got := r.hook("team-1", "one", search); (strings.TrimSpace(got) == fleetdsUser) == has {
				t.Errorf("owner %q, search %v: %q", owner, search, got)
			}
		}
		if (len(r.asked) > n) != has {
			t.Errorf("owner %q: asked %+v", owner, r.asked[n:])
		}
	}
}

func TestWhoseWordsStandAtTheTerminal(t *testing.T) {
	ada, bob := "ada@example.com", "bob@example.com"
	type step struct{ who, keys string } // "" is the hook of a message
	for _, x := range []struct {
		name  string
		steps []step
		last  string
	}{
		{"one after the other", []step{{ada, "a\r"}, {}, {bob, "b\r"}, {}}, bob},
		{"a draft from before her message was read", []step{{ada, "a\r"}, {bob, "b"}, {}, {ada, "c\r"}, {}}, ""},
		{"the same draft, with a new line", []step{{ada, "a\r"}, {bob, "b\n"}, {}, {ada, "c\r"}, {}}, ""},
		{"after that it is sure again", []step{{ada, "a\r"}, {bob, "b"}, {}, {ada, "c\r"}, {}, {ada, "d\r"}, {}}, ada},
		{"her own new line", []step{{ada, "a\n"}, {ada, "b\r"}, {}}, ada},
	} {
		r := newMemoryRig(t)
		for _, s := range x.steps {
			if s.who == "" {
				r.hook("team-1", "words", false)
				continue
			}
			r.types(r.by(s.who), "team-1", []byte(s.keys))
		}
		got := ""
		if w := r.writer("team-1"); w != nil {
			got = w.login
		}
		if got != x.last {
			t.Errorf("%s: %q, want %q", x.name, got, x.last)
		}
	}
	// What a person's terminal sends by itself takes the session from nobody, and what they type does.
	for keys, stays := range map[string]bool{"\x1b[I": true, "\x1b[?62;22c": true, "\x1b[<0;10;5M": true, "\x1bP>|term 1\x1b\\": true, "\x1b[A": true, "\x1b]11;rgb:1/1/1\x07": true,
		"2": false, "\x1b[50u": false, "\x1b": false, "\r": false, "\x1b[200~!x\x1b[201~": false, "\x1b[13;1u": false} {
		r := newMemoryRig(t)
		r.writes(r.by(ada), "team-1", "one")
		r.hook("team-1", "one", false)
		if r.types(r.by(ada), "team-1", []byte(keys)); r.writer("team-1") == nil {
			t.Errorf("her own %q", keys)
		}
		if r.types(r.by(bob), "team-1", []byte(keys)); (r.writer("team-1") != nil) != stays {
			t.Errorf("%q of another: stays %v", keys, !stays)
		}
	}
	// A message from the app says nothing of a draft at the terminal.
	r := newMemoryRig(t)
	r.types(r.by(bob), "team-1", []byte("b"))
	r.writes(r.by(ada), "team-1", "one")
	r.hook("team-1", "one", false)
	r.types(r.by(ada), "team-1", []byte("c\r"))
	if got := r.hook("team-1", "bc", false); strings.TrimSpace(got) != unsureWriter {
		t.Errorf("bob's draft and ada's Enter: %q", got)
	}
}

func TestAnEndedSessionLeavesNoWriter(t *testing.T) {
	t.Parallel()
	c, m, _ := chatsWithMemory(t)
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"hello"}`); rec.Code != 200 || m.in["chat-out"] == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if err := (heard{c.f, m}).End(t.Context(), "chat-out"); err != nil || m.in["chat-out"] != nil {
		t.Errorf("%v, left %+v", err, m.in["chat-out"])
	}
	// What was written before a session was made was for another of its name.
	r := newMemoryRig(t)
	r.writes(r.by("ada@example.com"), "team-1", "one")
	r.people(fleetapi.DeskSession{Name: "team-1", Created: time.Now().Add(time.Second)})
	if got := r.hook("team-1", "one", false); strings.TrimSpace(got) != unsureWriter {
		t.Errorf("told %q", got)
	}
}

// strings.EqualFold takes the Kelvin sign for a k.
func TestALoginThatLooksLikeAnother(t *testing.T) {
	const kelvin = "mar\u212a@example.com"
	if sameLogin(kelvin, "mark@example.com") || sameLogin(kelvin, kelvin) || sameLogin("", "") || !sameLogin("Mark@example.com", "mark@Example.com") {
		t.Error("sameLogin")
	}
	r := newMemoryRig(t)
	r.writes(r.by(kelvin), "team-1", "one")
	if r.hook("team-1", "one", false); len(r.asked) != 0 {
		t.Errorf("asked %+v", r.asked)
	}
	m := ChatMemory{Groups: r.m.g, Ask: r.Ask, Admin: func(agentchat.Chat) bool { return true }}
	if is := m.reach(agentchat.Chat{Profile: "help", Owner: "mark@example.com", Admin: true}, who.Person{Login: kelvin}); is.Reach != "" {
		t.Errorf("in a chat: %+v", is)
	}
}

// A desk that memory listens to still switches models and still knows who wrote.
func TestMemoryHidesNothingOfTheDesk(t *testing.T) {
	_, f := switchRig(t)
	d := ChatDesk(heard{f, &DeskMemory{}})
	if _, ok := deskAs[chatSwitcher](d); !ok {
		t.Error("no models to switch to")
	}
	if _, ok := deskAs[chatEnder](d); !ok {
		t.Error("no last words")
	}
	if wroteIn(d) == nil {
		t.Error("nobody wrote anything")
	}
}
