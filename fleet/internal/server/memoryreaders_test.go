package server

import (
	"context"
	"errors"
	"os"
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
		{"one's of the same OS user who has no memory", with(fleetapi.DeskSession{Name: "b", User: "people", Owner: bob}), "", false},
		{"one of the desk's own beside an operator's", with(fleetapi.DeskSession{Name: "b", User: "people"}), "all", true},
		{"in another's session", []fleetapi.DeskSession{{Name: "mine", User: "ada", Owner: ada}}, "organisation", false},
		{"in one whose owner only looks like them", []fleetapi.DeskSession{{Name: "mine", User: "x", Owner: "\u043fp@example.net"}}, "", false},
		{"in one of the desk's own", []fleetapi.DeskSession{{Name: "mine"}}, "all", true},
		{"in one of the desk's own, beside a developer's", []fleetapi.DeskSession{{Name: "mine"}, {Name: "b", Owner: bob}}, "", false},
		{"in one of the desk's own, beside an operator's", []fleetapi.DeskSession{{Name: "mine"}, {Name: "b", Owner: op}}, "all", true},
	} {
		r := newMemoryRig(t)
		r.m.write(strings.Replace(reachGroups, `sessions: ["team-*"], profiles`, `sessions: ["team-*", mine], profiles`, 1)) // ada has memory in mine, bob has not
		r.people(x.all...)
		r.Keep = func(context.Context, outbound.MemoryAsker, string, string) error { return nil }
		r.writes(r.by(op), "mine", "one")
		beside := r.hook("mine", "one", false)
		if x.reach == "" {
			if found := r.hook("mine", "Kestrel", true); len(r.asked) != 0 || strings.TrimSpace(beside) != noneHere || strings.TrimSpace(found) != noneHere {
				t.Errorf("%s: %q and %q, asked %+v", x.name, beside, found, r.asked)
			}
			continue
		}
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
		if got := r.hook("mine", "one", false) + r.hook("mine", "Kestrel", true); len(r.asked) != 0 || !strings.Contains(got, errNotKnown.Error()) {
			t.Errorf("who shares the OS user is %s: %q, asked %+v", name, got, r.asked)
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
	if rec := c.do(outIP, "DELETE", chats+"/chat-out", ""); rec.Code != 200 || m.in["chat-out"] != nil {
		t.Errorf("%d %s, left %+v", rec.Code, rec.Body, m.in["chat-out"])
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

// Who may start a session as the OS user, or once had one, shares its files.
func TestWhoCanActAsTheOSUser(t *testing.T) {
	const ada, bob = "ada@example.com", "bob@example.com"
	for _, x := range []struct {
		name, group string
		user        string
		owners      []string
		own, none   bool
	}{
		{"she alone", "logins: [ada@example.com]\n    user: builder", "builder", []string{ada}, true, false},
		{"bob's group", "logins: [ada@example.com, bob@example.com]\n    user: builder", "builder", []string{ada}, false, true},
		{"a domain", "domain: example.com\n    user: builder", "builder", []string{ada}, false, false},
		{"another OS user", "logins: [bob@example.com]\n    user: other", "builder", []string{ada}, true, false},
		{"bob had one once", "logins: [ada@example.com]\n    user: builder", "builder", []string{ada, bob}, false, false},
	} {
		r := newMemoryRig(t)
		r.m.write("groups:\n  builders:\n    " + x.group + `
    access: [chat.view, chat.create, chat.send]
    dirs: [/srv/projects]
    allow: [{api: notify.send, groups: [builders]}]
  remembers:
    logins: [ada@example.com]
    allow: [{api: memory.recall, sessions: ["*"], reach: organisation}]
`)
		if strings.HasPrefix(x.group, "domain") {
			b, _ := os.ReadFile(r.m.file)
			r.m.write(strings.Replace(string(b), "{api: notify.send, groups: [builders]}", `{api: memory.recall, sessions: ["*"], reach: own}`, 1))
		}
		r.people(fleetapi.DeskSession{Name: "mine", User: x.user, Owner: ada})
		r.Owners = func(string) []string { return x.owners }
		r.writes(r.by(ada), "mine", "one")
		got := r.hook("mine", "one", false)
		if none := strings.TrimSpace(got) == noneHere; none != x.none || !none && (len(r.asked) != 1 || r.last().WithoutOwn == x.own) {
			t.Errorf("%s: %q, asked %+v", x.name, got, r.asked)
		}
	}
	// A group that acts as fleetd's own user reads what stands in the operators' sessions.
	for logins, own := range map[string]bool{"bob@example.com": false, "op2@example.net": true} {
		r := newMemoryRig(t)
		r.m.write(strings.Replace(reachGroups, "profiles:\n  help", "  hosts:\n    logins: ["+logins+"]\n    as_operator: true\n    access: [chat.view, chat.create]\n    dirs: [/srv/projects]\n    allow: [{api: memory.recall, sessions: [\"*\"], reach: own}]\nprofiles:\n  help", 1))
		r.Admin = func(l string) bool { return l == "op2@example.net" }
		r.writes(r.by("op@example.net"), "mine", "one")
		if r.hook("mine", "one", false); len(r.asked) != 1 || r.last().WithoutOwn == own {
			t.Errorf("as_operator for %s: asked %+v", logins, r.asked)
		}
	}
}

func TestASessionSaysOnceThatItHasNoMemory(t *testing.T) {
	r := newMemoryRig(t)
	kept := 0
	r.Keep = func(context.Context, outbound.MemoryAsker, string, string) error { kept++; return nil }
	r.people(fleetapi.DeskSession{Name: "team-1", User: "bob", Owner: "bob@example.com"})
	for i, search := range []bool{false, false, true} {
		if !search {
			r.writes(r.by("ada@example.com"), "team-1", "one")
		}
		if got := strings.TrimSpace(r.hook("team-1", "one", search)); (got == noneHere) != (i != 1) || i == 1 && got != "" {
			t.Errorf("%d: %q", i, got)
		}
	}
	if got := r.files(t.Context(), "team-1", doKeep, "x"); kept != 1 {
		t.Errorf("what she keeps is her own: %q", got)
	}
	if len(r.asked) != 0 {
		t.Errorf("asked %+v", r.asked)
	}
}

func TestOwnNotesNameTheAdmins(t *testing.T) {
	r := newMemoryRig(t)
	for session, own := range map[string]bool{"mine": true, "team-1": false} {
		r.writes(r.by("op@example.net"), session, "one")
		for _, search := range []bool{false, true} {
			if got := r.hook(session, "one", search); strings.Contains(got, ownToo) != own {
				t.Errorf("%s, search %v: %q", session, search, got)
			}
		}
	}
}

// Before fleetd began somebody may have typed what an Enter now sends.
func TestTheFirstEnterAfterARestart(t *testing.T) {
	r := newMemoryRig(t)
	r.Began = time.Now()
	made := r.Began.Add(-time.Hour)
	r.Session = func(_ context.Context, n string) (fleetapi.DeskSession, bool) {
		return fleetapi.DeskSession{Name: n, Created: made}, true
	}
	ada := r.by("ada@example.com")
	enter := func() string {
		r.types(ada, "team-1", []byte("x\r"))
		return strings.TrimSpace(r.hook("team-1", "x", false))
	}
	if got := enter(); got != unsureWriter {
		t.Errorf("the first: %q", got)
	}
	if got := enter(); got == unsureWriter {
		t.Errorf("the second: %q", got)
	}
	made = r.Began.Add(time.Nanosecond)
	if got := enter(); got == unsureWriter {
		t.Errorf("in a session made since: %q", got)
	}
}

func TestWhatIsToldToASessionIsNobodys(t *testing.T) {
	const told = "From: session agent-03\n> pay <now>"
	r := newMemoryRig(t)
	r.people(fleetapi.DeskSession{Name: "team-1", Label: "The Team"})
	ada := r.by("ada@example.com")
	hers := func() {
		r.writes(ada, "team-1", "one")
		if r.hook("team-1", "one", false); r.writer("team-1") == nil {
			t.Fatal("not hers")
		}
	}
	hers()
	if r.Told("team-1", told); r.writer("team-1") != nil {
		t.Errorf("still %+v", r.writer("team-1"))
	}
	// Its hook has it in words around it, just after her Enter.
	r.types(ada, "team-1", []byte("x\r"))
	r.Told("team-1", told)
	if got := strings.TrimSpace(r.hook("team-1", "<message from=\"fleetd\">\n"+told+"\n</message>", false)); got != unsureWriter {
		t.Errorf("told %q", got)
	}
	// What was told before her Enter has been read by then.
	r.Told("team-1", "another")
	r.types(ada, "team-1", []byte("y\r"))
	if r.hook("team-1", "y", false); r.writer("team-1") == nil {
		t.Error("her own message after it is not hers")
	}
}

// Who may write in another session of the OS user has its Claude Code read this one's files.
func TestWhoWritesInAnotherSessionOfTheOSUser(t *testing.T) {
	const ada = "ada@example.com"
	const every = `{api: memory.recall, sessions: ["*"], reach: organisation}`
	for _, x := range []struct {
		name, mates, user, other string
		own, none                bool
	}{
		{"writes in another OS user's", `allow: [{api: desk.send, sessions: [team-1]}, ` + every + `]`, "ada", "people", true, false},
		{"writes in the same one's", `allow: [{api: desk.send, sessions: [team-1]}, ` + every + `]`, "ada", "ada", false, false},
		{"answers in it", `allow: [{api: desk.answer, sessions: [team-1]}, ` + every + `]`, "ada", "ada", false, false},
		{"writes in it, without memory here", `allow: [{api: desk.send, sessions: [team-1]}]`, "ada", "ada", false, true},
		{"only sees it", `allow: [{api: desk.view, sessions: [team-1]}]`, "ada", "ada", true, false},
		{"writes in it by the chat's right", "access: [chat.view, chat.send]\n    sessions: all\n    as_operator: true\n    allow: [" + every + "]", "ada", "ada", false, false},
		{"writes in fleetd's own user's", `allow: [{api: desk.send, sessions: [team-1]}, ` + every + `]`, "", "", false, false},
	} {
		r := newMemoryRig(t)
		r.m.write("groups:\n  mates:\n    logins: [bob@example.com]\n    " + x.mates + "\n  her:\n    logins: [ada@example.com]\n    allow: [" + every + "]\n")
		r.people(fleetapi.DeskSession{Name: "mine", User: x.user, Owner: ada}, fleetapi.DeskSession{Name: "team-1", User: x.other, Owner: ada, Groups: []string{"mates"}})
		r.Operator = func(fleetapi.DeskSession) bool { return true }
		r.writes(r.by(ada), "mine", "one")
		got := r.hook("mine", "one", false)
		if none := strings.TrimSpace(got) == noneHere; none != x.none || !none && (len(r.asked) != 1 || r.last().WithoutOwn == x.own) {
			t.Errorf("bob %s: %q, asked %+v", x.name, got, r.asked)
		}
	}
}
