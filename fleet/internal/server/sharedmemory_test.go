package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Reach shared: what a company shares, and nothing else.

const sharedEvery = `{api: memory.recall, sessions: ["*"], profiles: ["*"], reach: shared}`

func sharedGroups(viewers string) string {
	return "groups:\n  builders:\n    logins: [ada@example.com]\n    allow: [{api: desk.send, sessions: [\"*\"]}, {api: agents.chat, profiles: [help]}, " + sharedEvery + "]\n" + viewers +
		"profiles:\n  help: {agents: [agent-07], repos: [web]}\n"
}

func newSharedRig(t *testing.T, boundary, viewers string) *memoryRig {
	r := newMemoryRig(t)
	r.m.g.WideMemory, r.m.g.Boundary = false, boundary
	r.m.write(sharedGroups(viewers))
	return r
}

// hints are words of there being more than what is shared.
func hints(text string) bool {
	low := strings.ToLower(text)
	return slices.ContainsFunc([]string{"yours alone", "your own", "own memory", "left out", "operator", "admins"}, func(w string) bool { return strings.Contains(low, w) })
}

func TestSharedAsksNothingOfTheOSUser(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	r.people(fleetapi.DeskSession{Name: "mine", User: "team", Owner: "ada@example.com"}, fleetapi.DeskSession{Name: "theirs", User: "team", Owner: "eve@example.org"})
	r.Owners = func(string) []string { return []string{"ada@example.com", "bob@example.com"} }
	want := outbound.MemoryAsker{Login: "ada@example.com", Email: "ada@example.com", Reach: "shared", WithoutOwn: true, Boundary: "acme"}
	r.writes(r.by("ada@example.com"), "mine", "one")
	for _, search := range []bool{false, true} {
		got := r.hook("mine", "one", search)
		if !strings.Contains(got, "Kestrel.") || hints(got) {
			t.Errorf("search %v: %q", search, got)
		}
		if a := r.last(); a.Login != want.Login || a.Reach != want.Reach || !a.WithoutOwn || a.Boundary != want.Boundary {
			t.Errorf("search %v: asked for %+v, want %+v", search, a, want)
		}
	}
	r.notes = nil
	if got := r.hook("mine", "one", true); hints(got) || !strings.Contains(got, "Nothing in memory fits.") {
		t.Errorf("nothing found: %q", got)
	}
	// Under fleetd's own user too.
	r.people(fleetapi.DeskSession{Name: "mine", Owner: "ada@example.com"})
	r.asked = nil
	if r.hook("mine", "one", true); len(r.asked) != 1 {
		t.Error("nothing under fleetd's own user")
	}
}

func TestSharedNeedsTheRightOfEverybodyWhoReads(t *testing.T) {
	const view = `{api: desk.view, sessions: ["*"]}`
	for _, x := range []struct {
		name, boundary, viewers string
		told                    bool
		says                    string
	}{
		{"a reader with it", "acme", "  viewers:\n    logins: [bob@example.com]\n    allow: [" + view + ", " + sharedEvery + "]\n", true, ""},
		{"a reader without it", "acme", "  viewers:\n    logins: [bob@example.com]\n    allow: [" + view + "]\n", false, "the group viewers"},
		{"a domain with it", "acme", "  viewers:\n    domain: example.net\n    allow: [" + view + ", " + sharedEvery + "]\n", true, ""},
		{"a domain without it", "acme", "  viewers:\n    domain: example.net\n    allow: [" + view + "]\n", false, "the group viewers"},
		{"no boundary", "", "", false, ""},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newSharedRig(t, x.boundary, x.viewers)
			r.writes(r.by("ada@example.com"), "mine", "one")
			got := r.hook("mine", "one", false)
			if (len(r.asked) == 1) != x.told || strings.Contains(got, "Kestrel.") != x.told {
				t.Fatalf("asked %+v, said %q", r.asked, got)
			}
			if !x.told && (!strings.Contains(got, x.says) || strings.Contains(got, "@") || hints(got)) {
				t.Errorf("said %q, want %q and no name", got, x.says)
			}
		})
	}
	// The session's owner has no right to it.
	r := newSharedRig(t, "acme", "")
	r.people(fleetapi.DeskSession{Name: "mine", User: "eve", Owner: "eve@example.org"})
	r.writes(r.by("ada@example.com"), "mine", "one")
	if got := r.hook("mine", "one", false); len(r.asked) != 0 || !strings.Contains(got, ownerOf) || strings.Contains(got, "@") {
		t.Errorf("read by an owner without the right: asked %+v, said %q", r.asked, got)
	}
}

func TestAnAdminHasSharedAndNoMore(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	admin := &Caller{Login: "boss@example.net", Role: string(fleetapi.RoleAdmin), Person: who.Person{Login: "boss@example.net"}}
	r.writes(context.WithValue(context.Background(), callerKey{}, admin), "mine", "one")
	if r.hook("mine", "one", false); len(r.asked) != 1 || r.last().Reach != "shared" || !r.last().WithoutOwn {
		t.Errorf("asked %+v", r.asked)
	}
}

func TestSharedKeepsNothingAndProposes(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	var kept int
	var from []string
	keep := func(context.Context, outbound.MemoryAsker, string, string) error { kept++; return nil }
	suggest := func(_ context.Context, by, _, _ string, _ time.Time) (string, error) {
		from = append(from, by)
		return "mira", nil
	}
	r.Keep, r.Suggest = keep, suggest
	r.answers(r.by("ada@example.com"), "mine")
	if got := r.files(context.Background(), "mine", doKeep, "Tabs."); kept != 0 || !strings.HasPrefix(got, "It was not kept: ") || hints(got) {
		t.Errorf("keep in a session: %d kept, %q", kept, got)
	}
	if got := r.files(context.Background(), "mine", doSuggest, "Tabs."); !strings.Contains(got, "not there before somebody has said yes") {
		t.Errorf("suggest in a session: %q", got)
	}
	m := ChatMemory{Groups: r.m.g, Ask: r.Ask, KeepOwn: keep, Suggest: suggest}
	c, ada := agentchat.Chat{ID: "c1", Profile: "help", Owner: "ada@example.com"}, who.Person{Login: "ada@example.com", Name: "Ada"}
	if got := m.Keep(t.Context(), c, ada, "Tabs.", false); kept != 0 || !strings.HasPrefix(got, "It was not kept: ") || hints(got) {
		t.Errorf("keep in a chat: %d kept, %q", kept, got)
	}
	m.Keep(t.Context(), c, ada, "Tabs.", true)
	if len(from) != 2 || !strings.Contains(from[0], "ada@example.com") || !strings.HasPrefix(from[1], "ada@example.com (Ada), in chat c1") {
		t.Errorf("proposed by %q", from)
	}
	got, err := m.Notes(t.Context(), c, ada, "Kestrel", true)
	if a := r.last(); err != nil || !strings.Contains(got, "Kestrel.") || hints(got) || a.Reach != "shared" || a.Boundary != "acme" || !a.WithoutOwn {
		t.Errorf("a chat's search: %q, %v, asked %+v", got, err, a)
	}
}

func TestTheOtherReachesAreRefusedUnlessSwitchedOn(t *testing.T) {
	file := filepath.Join(t.TempDir(), "customize.yaml")
	put := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(sharedGroups(""))
	var said []string
	g := &Groups{Path: file, Boundary: "acme", Tell: func(s string) { said = append(said, s) }}
	ada := tailnet.Who{Login: "ada@example.com"}
	if len(g.Of(ada)) != 1 {
		t.Fatal("shared is refused")
	}
	for _, reach := range []string{"own", "organisation", "all"} {
		put(strings.ReplaceAll(sharedGroups(""), "reach: shared", "reach: "+reach))
		of := g.Of(ada)
		if len(of) != 1 || len(of[0].Allow) != 2 || reachOf(of, func(allow.Rule) bool { return true }) != "" {
			t.Errorf("%s: want all rights but memory: %+v", reach, of)
		}
		if _, err := g.check(strings.ReplaceAll(sharedGroups(""), "reach: shared", "reach: "+reach)); err == nil {
			t.Errorf("%s: a check takes it", reach)
		}
		if !strings.Contains(g.Warning(), "no group has memory") {
			t.Errorf("%s: warning %q", reach, g.Warning())
		}
		if last := said[len(said)-1]; !strings.Contains(last, `reach "`+reach+`" is not switched on`) || !strings.Contains(last, "wide: true") {
			t.Errorf("%s: said %q", reach, last)
		}
	}
	// The same at a start, and without a boundary.
	for _, start := range []*Groups{{Path: file, Boundary: "acme"}, {Path: file, WideMemory: true}} {
		if of := start.Of(ada); len(of) != 1 || len(of[0].Allow) != 2 {
			t.Errorf("after a start: %+v", of)
		}
	}
	put(sharedGroups(""))
	if of := g.Of(ada); len(of) != 1 || len(of[0].Allow) != 3 || g.Warning() != "" || !strings.Contains(said[len(said)-1], "good again") {
		t.Errorf("put right: %+v, %q, said %q", of, g.Warning(), said[len(said)-1])
	}
	none := &Groups{Path: file}
	if of := none.Of(ada); len(of) != 1 || len(of[0].Allow) != 2 || !strings.Contains(none.Warning(), "boundary: acme") {
		t.Errorf("no boundary: %+v, %q", of, none.Warning())
	}
	put("groups:\n  builders:\n    logins: [ada@example.com]\n    allow: [{api: desk.send}]\n")
	if of := (&Groups{Path: file, Boundary: "acme"}).Of(ada); len(of) != 0 {
		t.Errorf("a file wrong in another way: %+v", of)
	}
	put(strings.ReplaceAll(sharedGroups(""), "reach: shared", "reach: all"))
	wide := &Groups{Path: file, Boundary: "acme", WideMemory: true}
	if of := wide.Of(ada); len(of) != 1 || reachOf(of, func(allow.Rule) bool { return true }) != "all" {
		t.Errorf("switched on: %+v", of)
	}
}

// own and shared have nothing in common, and together they are organisation.
func TestSharedIsNotLessThanOwn(t *testing.T) {
	for _, x := range []struct{ a, b, both string }{
		{"shared", "own", ""}, {"own", "shared", ""}, {"shared", "shared", "shared"}, {"shared", "organisation", "shared"},
		{"all", "shared", "shared"}, {"organisation", "own", "own"}, {"", "shared", ""}, {"all", "", ""},
	} {
		if got := lesser(x.a, x.b); got != x.both {
			t.Errorf("%q and %q both have %q, want %q", x.a, x.b, got, x.both)
		}
	}
	rule := func(reach string) Grant {
		g := Grant{Name: reach}
		g.Allow = []allow.Rule{{API: allow.MemoryRecall, Reach: reach}}
		return g
	}
	every := func(allow.Rule) bool { return true }
	for _, two := range [][]Grant{{rule("own"), rule("shared")}, {rule("shared"), rule("own")}} {
		if got := reachOf(two, every); got != "organisation" {
			t.Errorf("own and shared give %q", got)
		}
	}
}

func TestSharedAsker(t *testing.T) {
	r := newSharedRig(t, "acme", "  viewers:\n    logins: [bob@example.com]\n    allow: [{api: desk.view, sessions: [\"*\"]}]\n")
	g, every := r.m.g, func(allow.Rule) bool { return true }
	ada, bob := who.Person{Login: "ada@example.com"}, who.Person{Login: "bob@example.com"}
	of := func(p who.Person) []Grant { return g.Of(tailnet.Who{Login: p.Login}) }
	if a, err := g.SharedAsker(ada, of(ada), false, nil, every, nil); err != nil || a.Reach != "shared" || a.Boundary != "acme" || !a.WithoutOwn {
		t.Errorf("ada: %+v, %v", a, err)
	}
	if a, err := g.SharedAsker(bob, of(bob), false, nil, every, nil); err == nil {
		t.Errorf("bob has no right: %+v", a)
	}
	if a, err := g.SharedAsker(who.Person{}, of(ada), true, nil, every, nil); err == nil {
		t.Errorf("nobody: %+v", a)
	}
	if a, err := g.SharedAsker(who.Person{Login: "\u212aim@example.com"}, of(ada), true, nil, every, nil); err == nil {
		t.Errorf("a login that is not plain: %+v", a)
	}
	_, err := g.SharedAsker(ada, of(ada), false, nil, every, func(gr Grant) bool { return gr.Name == "viewers" })
	if err == nil || !strings.Contains(err.Error(), "the group viewers") {
		t.Errorf("read along by somebody without the right: %v", err)
	}
	g.Boundary = ""
	if a, err := g.SharedAsker(ada, of(ada), true, nil, every, nil); err == nil || !strings.Contains(err.Error(), "memory.boundary") {
		t.Errorf("without a boundary: %+v, %v", a, err)
	}
}
