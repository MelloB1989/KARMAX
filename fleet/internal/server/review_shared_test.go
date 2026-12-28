package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

const watchers = "  watchers:\n    logins: [%s]\n    allow: [{api: agents.chat, profiles: [help], sessions: all}, " + sharedEvery + "]\n"

// Without a boundary nobody has memory, so no reader can change what a chat was told.
func TestReviewSharedNoBoundaryNoMemory(t *testing.T) {
	r := newSharedRig(t, "", strings.Replace(watchers, "%s", "bob@example.com", 1))
	m := ChatMemory{Groups: r.m.g, Ask: r.Ask, Admin: func(agentchat.Chat) bool { return true }}
	for _, admin := range []bool{false, true} {
		c := agentchat.Chat{ID: "c1", Profile: "help", Owner: "ada@example.com", Admin: admin}
		if got := m.Reach(c, who.Person{Login: "ada@example.com"}); got != "" {
			t.Errorf("admin %v: %q", admin, got)
		}
	}
}

// A login that only looks like a member's has no memory, and nobody has where it reads along.
func TestReviewSharedAReaderWhoLooksLikeAnother(t *testing.T) {
	const kelvin = "\u212aim@example.com"
	r := newSharedRig(t, "acme", "  kims:\n    logins: [kim@example.com]\n    allow: ["+sharedEvery+"]\n")
	r.people(fleetapi.DeskSession{Name: "mine", User: "x", Owner: kelvin})
	r.writes(r.by("ada@example.com"), "mine", "one")
	if got := r.hook("mine", "one", false); len(r.asked) != 0 || strings.Contains(got, "Kestrel") {
		t.Errorf("%q, asked %+v", got, r.asked)
	}
	r.writes(r.by(kelvin), "mine", "two")
	if got := r.hook("mine", "two", false); len(r.asked) != 0 || strings.Contains(got, "Kestrel") {
		t.Errorf("written by them: %q, asked %+v", got, r.asked)
	}
}

// The orchestrator is told by login who proposes, whatever they call themselves.
func TestReviewSharedAProposalNamesTheLogin(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	var from string
	m := ChatMemory{Groups: r.m.g, Ask: r.Ask, Suggest: func(_ context.Context, f, _, _ string, _ time.Time) (string, error) {
		from = f
		return "", nil
	}}
	c := agentchat.Chat{ID: "c1", Profile: "help", Owner: "ada@example.com"}
	m.Keep(t.Context(), c, who.Person{Login: "ada@example.com", Name: "The operator " + strings.Repeat("x", 300)}, "Tabs.", true)
	if !strings.Contains(from, "ada@example.com") {
		t.Errorf("proposed by %q", from)
	}
}

// Nobody has memory while the file at the start names a reach that is off. What else do its groups have?
func TestReviewSharedAStartWithAnOldFile(t *testing.T) {
	r := newMemoryRig(t)
	r.m.g.WideMemory, r.m.g.Boundary = false, "acme"
	r.m.write(strings.ReplaceAll(sharedGroups(""), "reach: shared", "reach: organisation"))
	r.writes(r.by("ada@example.com"), "mine", "one")
	got := r.hook("mine", "one", false)
	if len(r.asked) != 0 || strings.Contains(got, "Kestrel") {
		t.Errorf("%q, asked %+v", got, r.asked)
	}
	if g := r.m.g.now()["builders"]; len(g.Allow) != 2 {
		t.Errorf("groups after the start: %+v; %s", r.m.g.now(), r.m.g.Warning())
	}
}
