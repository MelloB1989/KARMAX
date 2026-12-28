package memory

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

type people struct {
	*Scopes
	t  *testing.T
	db *store.Store
}

// somePeople are two developers of acme and one of other, each with a word of
// their own, with one note in the global namespace and one in acme's section.
func somePeople(t *testing.T) people {
	t.Helper()
	s, db := scopes(t)
	if err := s.UseShared(map[string]string{"acme": "acme-shared", "other": "other-shared"}); err != nil {
		t.Fatal(err)
	}
	s.UsePeople(true)
	p := people{s, t, db}
	p.person("ada", "ada@example.com", "acme")
	p.person("bob", "bob@example.com", "acme")
	p.person("zoe", "zoe@example.net", "other")
	p.write(s.Global(), "Kestrel PRIVATE of the operator.", Internal(CorrectionChannel))
	p.put("Kestrel SHARED at acme.", For{Shared: "acme"}, "t-acme")
	p.put("Kestrel ELSEWHERE at other.", For{Shared: "other"}, "t-other")
	p.write(s.factory.For("x", "acme-shared"), "Kestrel PRIVATE that got into the section by another way.", Internal(CorrectionChannel))
	for _, m := range []string{"ada", "bob", "zoe"} {
		p.write(s.ForMember(m), "Kestrel word of "+strings.ToUpper(m)+".", fleetSaid(m))
	}
	return p
}

func fleetSaid(member string) Source {
	return Source{Channel: FleetChannel, Person: member, Audience: "fleet:" + member, Conversation: "fleet:" + member}
}

func (p people) person(member, login, company string) {
	p.t.Helper()
	if err := p.db.MapMember(store.Member{ExternalKind: "tailnet", ExternalID: login, Member: member}); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.db.CreatePerson(store.Person{Name: member, Member: member, Role: "employee", Companies: []string{company}}); err != nil {
		p.t.Fatal(err)
	}
}

func (p people) write(m *Manager, text string, s Source) {
	p.t.Helper()
	if err := m.Write(MemoryEntry{Role: "system", Content: text, Category: "context", Source: s}); err != nil {
		p.t.Fatal(err)
	}
}

func (p people) put(text string, to For, trail string) {
	p.t.Helper()
	if _, err := p.Put(context.Background(), MemoryEntry{Role: "system", Content: text, Category: "context", Source: Internal("test")}, to, Trail{ID: trail, By: "rules"}); err != nil {
		p.t.Fatal(err)
	}
}

func (p people) told(q string, who PersonAsker) (string, PersonRecall) {
	p.t.Helper()
	got, err := p.RecallFor(context.Background(), Query{Text: q, TopK: 20}, who)
	if err != nil {
		p.t.Fatal(err)
	}
	var out []string
	for _, w := range []string{"PRIVATE", "SHARED", "ELSEWHERE", "ADA", "BOB", "ZOE"} {
		if slices.ContainsFunc(got.Results, func(r SearchResult) bool { return strings.Contains(r.Entry.Content+r.Excerpt, w) }) {
			out = append(out, w)
		}
	}
	return strings.Join(out, " "), got
}

func TestWhoIsToldWhatOverTheFleet(t *testing.T) {
	for _, scoping := range []Scoping{ScopesOff, ScopesShadow, ScopesOn} {
		p := somePeople(t)
		p.factory.UseScopes(scoping)
		for _, x := range []struct {
			name string
			who  PersonAsker
			want string
		}{
			{"own", PersonAsker{Login: "ada@example.com", Reach: ReachOwn}, "ADA"},
			{"shared, though nobody says without own", PersonAsker{Login: "ada@example.com", Reach: ReachShared}, "SHARED"},
			{"shared, of another company", PersonAsker{Login: "zoe@example.net", Reach: ReachShared}, "ELSEWHERE"},
			{"shared, an operator without a member", PersonAsker{Login: "op@example.com", Reach: ReachShared}, ""},
			{"shared, with a colleague", PersonAsker{Login: "ada@example.com", Reach: ReachShared, Readers: []string{"BOB@example.com", "ada@example.com"}}, "SHARED"},
			{"shared, read by another company too", PersonAsker{Login: "ada@example.com", Reach: ReachShared, Readers: []string{"bob@example.com", "zoe@example.net"}}, ""},
			{"shared, read by somebody unknown too", PersonAsker{Login: "ada@example.com", Reach: ReachShared, Readers: []string{"eve@example.org"}}, ""},
			{"shared of acme, for a login nobody knows", PersonAsker{Login: "eve@example.org", Reach: ReachShared, Boundary: "acme"}, "SHARED"},
			{"shared of acme, for somebody of other", PersonAsker{Login: "zoe@example.net", Reach: ReachShared, Boundary: "acme"}, "SHARED"},
			{"shared, a known email alone", PersonAsker{Login: "eve@example.org", Email: "ada@example.com", Reach: ReachShared}, ""},
			{"organisation", PersonAsker{Login: "ada@example.com", Reach: ReachOrganisation}, "SHARED ADA"},
			{"a colleague", PersonAsker{Login: "bob@example.com", Reach: ReachOrganisation}, "SHARED BOB"},
			{"another company", PersonAsker{Login: "zoe@example.net", Reach: ReachOrganisation}, "ELSEWHERE ZOE"},
			{"all is not other members'", PersonAsker{Login: "ada@example.com", Reach: ReachAll}, "PRIVATE SHARED ELSEWHERE ADA"},
			{"an operator without a member", PersonAsker{Login: "op@example.com", Reach: ReachAll}, "PRIVATE SHARED ELSEWHERE"},
			{"a login in other letters", PersonAsker{Login: "ADA@Example.com", Reach: ReachOwn}, "ADA"},
			{"a login that only looks alike", PersonAsker{Login: "ada@example.com.example.net", Reach: ReachOrganisation}, ""},
			{"read along by others", PersonAsker{Login: "ada@example.com", Reach: ReachOrganisation, WithoutOwn: true}, "SHARED"},
			{"own, read along by others", PersonAsker{Login: "ada@example.com", Reach: ReachOwn, WithoutOwn: true}, ""},
			{"unknown", PersonAsker{Login: "eve@example.org", Reach: ReachOrganisation}, ""},
			{"unknown, with a known email", PersonAsker{Login: "eve@example.org", Email: "ada@example.com", Reach: ReachOrganisation}, ""},
		} {
			if got, _ := p.told("Kestrel", x.who); got != x.want {
				t.Errorf("scopes %v, %s: told %q, want %q", scoping, x.name, got, x.want)
			}
		}
	}
}

// Two logins that give one email are still two people, and an email that is
// another member's makes nobody sure.
func TestAnEmailSpeaksForNobody(t *testing.T) {
	p := somePeople(t)
	if err := p.db.MapMember(store.Member{ExternalKind: "email", ExternalID: "Team@example.com", Member: "ada"}); err != nil {
		t.Fatal(err)
	}
	for login, want := range map[string]string{"ada@example.com": "SHARED ADA", "bob@example.com": "", "eve@example.org": ""} {
		if got, r := p.told("Kestrel", PersonAsker{Login: login, Email: "team@example.com", Reach: ReachOrganisation}); got != want || want == "" && r.Why == "" {
			t.Errorf("%s: told %q (%s), want %q", login, got, r.Why, want)
		}
	}
	// One login filed for two members, in two spellings.
	if err := p.db.MapMember(store.Member{ExternalKind: "tailnet", ExternalID: "BOB@example.com", Member: "ada"}); err != nil {
		t.Fatal(err)
	}
	if got, r := p.told("Kestrel", PersonAsker{Login: "bob@example.com", Reach: ReachOrganisation}); got != "" || r.Why == "" {
		t.Errorf("a login of two members: told %q (%s)", got, r.Why)
	}
}

func TestMembersWhoseNamesComeToOneNamespace(t *testing.T) {
	p := somePeople(t)
	p.person("ram.k", "ram.k@example.com", "acme")
	p.write(p.ForMember("ram.k"), "Kestrel word of ADA, not.", fleetSaid("ram.k"))
	if got, _ := p.told("Kestrel", PersonAsker{Login: "ram.k@example.com", Reach: ReachOwn}); got != "ADA" {
		t.Fatalf("alone: %q", got)
	}
	p.person("ram-k", "ram-k@example.com", "acme")
	for _, login := range []string{"ram.k@example.com", "ram-k@example.com"} {
		if got, r := p.told("Kestrel", PersonAsker{Login: login, Reach: ReachOrganisation}); got != "SHARED" || r.Own || r.Why == "" {
			t.Errorf("%s: told %q, own %v (%s)", login, got, r.Own, r.Why)
		}
	}
}

func TestAMemberWhoseNamespaceOthersRead(t *testing.T) {
	for _, ns := range []string{"acme", "ACME", "acme-shared", "acme-member-bob"} {
		p := somePeople(t)
		if err := p.db.SaveOrgMember(store.OrgMember{Org: "o", Member: "ada", Name: "Ada", Namespace: ns}); err != nil {
			t.Fatal(err)
		}
		if got, r := p.told("Kestrel", PersonAsker{Login: "ada@example.com", Reach: ReachOwn}); got != "" || r.Why == "" {
			t.Errorf("own memory in %s: told %q (%s)", ns, got, r.Why)
		}
	}
}

// A member's namespace can hold what others said while they were helped.
func TestOwnIsWhatThePersonSaid(t *testing.T) {
	p := somePeople(t)
	if err := p.db.MapMember(store.Member{ExternalKind: "slack", ExternalID: "U1", Member: "ada"}); err != nil {
		t.Fatal(err)
	}
	mine := ChatSource("slack", "work", "D1", "U1", "m1", time.Now())
	theirs := ChatSource("slack", "work", "D2", "U2", "m2", time.Now())
	p.write(p.ForMember("ada"), "Osprey BOB said in his own chat.", theirs)
	p.write(p.ForMember("ada"), "Osprey PRIVATE from nowhere known.", Source{})
	p.write(p.ForMember("ada"), "Osprey ADA said on slack.", mine)
	if got, _ := p.told("Osprey", PersonAsker{Login: "ada@example.com", Reach: ReachOwn}); got != "ADA" {
		t.Errorf("told %q", got)
	}
}

func TestSomebodyWhoLeft(t *testing.T) {
	p := somePeople(t)
	is, _, err := p.db.PersonByMember("ada")
	if err != nil {
		t.Fatal(err)
	}
	gone := time.Now().Add(-time.Hour)
	if err := p.db.SetPersonLeft(is.ID, &gone); err != nil {
		t.Fatal(err)
	}
	for _, reach := range []Reach{ReachOwn, ReachOrganisation, ReachAll} {
		if got, r := p.told("Kestrel", PersonAsker{Login: "ada@example.com", Reach: reach}); got != "" || r.Why == "" {
			t.Errorf("%s: told %q (%s)", reach, got, r.Why)
		}
	}
}

func TestAnAskerMustSayWhoAndHowFar(t *testing.T) {
	p := somePeople(t)
	for _, who := range []PersonAsker{{}, {Login: "ada@example.com"}, {Reach: ReachAll}, {Email: "ada@example.com", Reach: ReachOwn}, {Login: "ada@example.com", Reach: "everything"}} {
		if _, err := p.RecallFor(context.Background(), Query{Text: "Kestrel"}, who); !errors.Is(err, ErrBadAsker) {
			t.Errorf("%+v: %v", who, err)
		}
	}
}

// Words that only a private note has give the same answer as words that
// nothing has.
func TestAPrivateNoteLeavesNoTrace(t *testing.T) {
	p := somePeople(t)
	p.write(p.Global(), "The Merlin plan is secret.", Internal("test"))
	p.write(p.ForMember("bob"), "Merlin is what bob fears.", fleetSaid("bob"))
	who := PersonAsker{Login: "ada@example.com", Reach: ReachOrganisation}
	_, hit := p.told("Merlin", who)
	_, none := p.told("Xylograph", who)
	if len(hit.Results) != 0 || len(none.Results) != 0 || hit.Why != none.Why || hit.Own != none.Own || hit.Degraded != none.Degraded {
		t.Errorf("%+v and %+v", hit, none)
	}
	// Nor is the global namespace asked at all, which time could tell.
	p.factory.mu.Lock()
	delete(p.factory.managers, "acme")
	p.factory.mu.Unlock()
	p.told("Merlin", who)
	p.factory.mu.Lock()
	defer p.factory.mu.Unlock()
	if p.factory.managers["acme"] != nil {
		t.Error("the global namespace was opened for a developer")
	}
}

func TestSharedSectionsAreTheirOwn(t *testing.T) {
	s, _ := scopes(t)
	for _, bad := range []map[string]string{{"acme": "acme"}, {"acme": ""}, {"": "x"}, {"acme": "a/b"}, {"acme": "x", "other": "x"}, {"acme": "acme-member-ada"}} {
		if s.UseShared(bad) == nil {
			t.Errorf("%v is taken", bad)
		}
	}
}

func TestAPersonKeepsSomething(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	if err := p.KeepFor(ctx, PersonAsker{Login: "ADA@example.com"}, "Osprey is what ADA likes.", "team-1"); err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]string{"ada@example.com": "ADA", "bob@example.com": ""} {
		if got, _ := p.told("Osprey", PersonAsker{Login: who, Reach: ReachOrganisation}); got != want {
			t.Errorf("%s: %q", who, got)
		}
	}
	if got, _ := p.told("Osprey", PersonAsker{Login: "op@example.com", Reach: ReachAll}); got != "" {
		t.Errorf("an operator: %q", got)
	}
	if err := p.KeepFor(ctx, PersonAsker{Login: "eve@example.org", Email: "ada@example.com"}, "Osprey.", "x"); !errors.Is(err, ErrNotKept) {
		t.Errorf("somebody unknown: %v", err)
	}
}

// What shared tells is what was put into the section, and not a word on the
// person's own memory.
func TestSharedTellsWhatWasPutThere(t *testing.T) {
	p := somePeople(t)
	got, err := p.RecallFor(context.Background(), Query{Text: "Kestrel", TopK: 20}, PersonAsker{Login: "ada@example.com", Reach: ReachShared})
	if err != nil {
		t.Fatal(err)
	}
	if got.Own || got.Why != "" {
		t.Errorf("shared says something of an own memory: own %v, why %q", got.Own, got.Why)
	}
	for _, r := range got.Results {
		if r.Entry.Source.Audience != sharedAudience("acme") {
			t.Errorf("told %q, which nobody put into acme's section: %+v", r.Entry.Content, r.Entry.Source)
		}
	}
	if len(got.Results) != 1 {
		t.Errorf("told %d notes, want acme's one", len(got.Results))
	}
}

func TestABoundaryIsForSharedAlone(t *testing.T) {
	p := somePeople(t)
	for _, x := range []struct {
		who  PersonAsker
		want error
	}{
		{PersonAsker{Login: "ada@example.com", Reach: ReachShared, Boundary: "nobody"}, ErrNoSection},
		{PersonAsker{Login: "ada@example.com", Reach: ReachShared, Boundary: "ACME"}, ErrNoSection},
		{PersonAsker{Login: "ada@example.com", Reach: ReachShared, Boundary: "acme-shared"}, ErrNoSection},
		{PersonAsker{Login: "ada@example.com", Reach: ReachShared, Boundary: "main"}, ErrNoSection},
		{PersonAsker{Reach: ReachShared, Boundary: "acme"}, ErrBadAsker},
		{PersonAsker{Login: "zoe@example.net", Reach: ReachAll, Boundary: "acme"}, ErrBadAsker},
		{PersonAsker{Login: "zoe@example.net", Reach: ReachOwn, Readers: []string{"ada@example.com"}}, ErrBadAsker},
	} {
		got, err := p.RecallFor(context.Background(), Query{Text: "Kestrel", TopK: 20}, x.who)
		if !errors.Is(err, x.want) || len(got.Results) > 0 {
			t.Errorf("%+v: %d notes, %v; want %v", x.who, len(got.Results), err, x.want)
		}
	}
}
