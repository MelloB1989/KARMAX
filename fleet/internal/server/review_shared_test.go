package server

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

const watchers = "  watchers:\n    logins: [%s]\n    allow: [{api: agents.chat, profiles: [help], sessions: all}, " + sharedEvery + "]\n"

// Without a boundary the companies of the readers decide what is told. A chat's session keeps what it was told, and
// begins anew only when Reach says something else: so a new reader, maybe of another company, has to change it.
func TestReviewSharedANewReaderOfAChat(t *testing.T) {
	r := newSharedRig(t, "", "")
	m := ChatMemory{Groups: r.m.g, Ask: r.Ask}
	c, ada := agentchat.Chat{ID: "c1", Profile: "help", Owner: "ada@example.com"}, who.Person{Login: "ada@example.com"}
	r.m.write(sharedGroups(strings.Replace(watchers, "%s", "bob@example.com", 1)))
	was, before := m.Reach(c, ada), m.reach(c, ada).Readers
	r.m.write(sharedGroups(strings.Replace(watchers, "%s", "bob@example.com, zoe@example.net", 1)))
	is, after := m.Reach(c, ada), m.reach(c, ada).Readers
	if slices.Equal(before, after) || len(before) == 0 {
		t.Fatalf("the test is wrong: readers %q, then %q", before, after)
	}
	if was == is {
		t.Errorf("readers %q became %q, and the chat's session goes on with what it was told: %q", before, after, is)
	}
}

// A login that only looks like a member's is not sent as that member's.
func TestReviewSharedAReaderWhoLooksLikeAnother(t *testing.T) {
	const kelvin = "\u212aim@example.com"
	r := newSharedRig(t, "", "")
	r.people(fleetapi.DeskSession{Name: "mine", User: "x", Owner: kelvin})
	is := memoryReach{Reach: "shared"}.readByOne(kelvin, "shared", ownerOf)
	if a := r.m.g.asker(who.Person{Login: "ada@example.com"}, is); slices.Contains(a.Readers, "kim@example.com") {
		t.Errorf("%q is asked for as %q", kelvin, a.Readers)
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
	t.Logf("groups after the start: %d; %s", len(r.m.g.now()), r.m.g.Warning())
}
