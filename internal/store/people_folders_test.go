package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAliasKeyFoldsSpellingNotNames(t *testing.T) {
	for in, want := range map[string]string{
		"Omar  Haddad": "omar haddad",
		"omar-haddad":  "omar haddad",
		"Ómar Haddad":  "omar haddad",
		"Omar bhai!":   "omar bhai",
		"  ":           "",
	} {
		if got := AliasKey(in); got != want {
			t.Errorf("AliasKey(%q) = %q, want %q", in, got, want)
		}
	}
	if AliasKey("Omar") == AliasKey("Omar Haddad") {
		t.Fatal("a first name folds into a full name")
	}
}

func TestASlugIsGivenOnceAndNeverShared(t *testing.T) {
	s := newTestStore(t)
	a := newPerson(t, s, "Omar Haddad", "colleague")
	b := newPerson(t, s, "Omar Haddad", "outsider")
	sa, err := s.GivePersonSlug(a.ID, a.Name)
	if err != nil || sa != "omar-haddad" {
		t.Fatalf("%q %v", sa, err)
	}
	sb, err := s.GivePersonSlug(b.ID, b.Name)
	if err != nil || sb != "omar-haddad-2" {
		t.Fatalf("a namesake got %q %v", sb, err)
	}
	// A new display name moves nothing.
	if again, err := s.GivePersonSlug(a.ID, "Omar H."); err != nil || again != sa {
		t.Fatalf("slug changed to %q %v", again, err)
	}
	if p, ok, err := s.PersonBySlug("omar-haddad-2"); err != nil || !ok || p.ID != b.ID {
		t.Fatalf("%+v %v %v", p, ok, err)
	}
	if _, err := s.GivePersonSlug("nobody", "Ghost"); !errors.Is(err, ErrNoPerson) {
		t.Fatalf("a folder for nobody: %v", err)
	}
}

func TestAnAliasOfTwoPeopleIsBoth(t *testing.T) {
	s := newTestStore(t)
	a := newPerson(t, s, "Omar Haddad", "colleague")
	b := newPerson(t, s, "Omar Farouk", "outsider")
	for _, p := range []Person{a, b} {
		if err := s.AddPersonAlias(p.ID, "Omar bhai"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddPersonAlias(a.ID, "OH"); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.PeopleByAlias("omar  BHAI"); err != nil || len(ids) != 2 {
		t.Fatalf("%v %v", ids, err)
	}
	if ids, _ := s.PeopleByAlias("oh"); !slices.Equal(ids, []string{a.ID}) {
		t.Fatalf("%v", ids)
	}
	if ok, err := s.RemovePersonAlias(b.ID, "Omar Bhai"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ids, _ := s.PeopleByAlias("Omar bhai"); !slices.Equal(ids, []string{a.ID}) {
		t.Fatalf("%v", ids)
	}
	if got, _ := s.PersonAliases(a.ID); !slices.Equal(got, []string{"OH", "Omar bhai"}) {
		t.Fatalf("%v", got)
	}
}

func TestAnUnresolvedNameIsCounted(t *testing.T) {
	s := newTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, n := range []string{"Priya", "priya", "Raj"} {
		if err := s.CountUnresolvedName(n, "facts/people/"+AliasKey(n)+".md", at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.UnresolvedNames()
	if err != nil || len(got) != 2 || got[0].Key != "priya" || got[0].Seen != 2 || got[0].LastPath != "facts/people/priya.md" {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.ForgetUnresolvedName("PRIYA"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.UnresolvedNames(); len(got) != 1 || got[0].Key != "raj" {
		t.Fatalf("%+v", got)
	}
}

// A moved document is read where it went: by its path, a section of it, and
// a link to it; a move back undoes the move.
func TestAMovedPathIsReadWhereItWent(t *testing.T) {
	s := newTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if err := s.AliasMemoryPath("facts/people/omar.md", "facts/people/omar-haddad/facts.md", at); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.MovedMemoryPath("facts/people/omar.md#2026-01-01-x"); got != "facts/people/omar-haddad/facts.md#2026-01-01-x" {
		t.Fatal(got)
	}
	if got, _ := s.MovedMemoryPath("facts/projects/kite.md"); got != "facts/projects/kite.md" {
		t.Fatal(got)
	}
	if err := s.ReplaceMemoryLinks([]MemoryLink{{FromID: "facts/projects/kite.md", ToID: "facts/people/omar.md", Relation: "lead"}}); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.ListMemoryLinks(); len(l) != 1 || l[0].ToID != "facts/people/omar-haddad/facts.md" {
		t.Fatalf("%+v", l)
	}
	if err := s.AliasMemoryPath("facts/people/omar-haddad/facts.md", "facts/people/omar.md", at); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.MovedMemoryPath("facts/people/omar.md"); got != "facts/people/omar.md" {
		t.Fatalf("a move back loops to %s", got)
	}
	if st, _ := s.MoveState("p1", 3); st != "" {
		t.Fatal(st)
	}
	if err := s.SetMoveState("p1", 3, "written", at); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.MoveState("p1", 3); st != "written" {
		t.Fatal(st)
	}
}

// A folder named by a phone number, as once given, is none, and a name given
// later makes a new one.
func TestAFolderNamedByANumberIsNone(t *testing.T) {
	s := newTestStore(t)
	p := newPerson(t, s, "Omar Haddad", "colleague")
	if _, err := s.GivePersonSlug(p.ID, "+1 555 000 1111"); !errors.Is(err, ErrNoFolderName) {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO subject_slugs (type, id, slug) VALUES (?, ?, ?)`, SubjectPerson, p.ID, "15550001111-s-whatsapp-net"); err != nil {
		t.Fatal(err)
	}
	if slug, has, err := s.PersonSlug(p.ID); has || err != nil {
		t.Fatalf("%q %v", slug, err)
	}
	if would, err := s.WouldPersonSlug(p.ID, p.Name); err != nil || would != "omar-haddad" {
		t.Fatalf("%q %v", would, err)
	}
	if slug, has, _ := s.PersonSlug(p.ID); has {
		t.Fatalf("working a name out stored %q", slug)
	}
	if slug, err := s.GivePersonSlug(p.ID, p.Name); err != nil || slug != "omar-haddad" {
		t.Fatalf("%q %v", slug, err)
	}
}

func TestPeopleNamesLeavesOutTheOperator(t *testing.T) {
	s := newTestStore(t)
	op := newPerson(t, s, "Ram Example", "operator")
	omar := newPerson(t, s, "Omar Haddad", "colleague")
	for id, alias := range map[string]string{op.ID: "Rambo", omar.ID: "Omi"} {
		if err := s.AddPersonAlias(id, alias); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.PeopleNames()
	if err != nil || strings.Join(got, ",") != "Omar Haddad,Omi" {
		t.Fatalf("%q %v", got, err)
	}
}
