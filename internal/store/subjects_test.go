package store

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestASubjectOfEachTypeHasItsOwnSlugsAndNames(t *testing.T) {
	s := newTestStore(t)
	for _, typ := range []string{SubjectCompany, SubjectProject, SubjectGroup, SubjectTopic} {
		if _, ok, err := s.SubjectSlug(typ, "kite"); err != nil || ok {
			t.Fatalf("%s: a slug before it was given: %v %v", typ, ok, err)
		}
		// The same name in every type is the same slug: a slug is unique within its type.
		if slug, err := s.GiveSubjectSlug(typ, "kite", "Kite Labs"); err != nil || slug != "kite-labs" {
			t.Fatalf("%s: %q %v", typ, slug, err)
		}
		if slug, err := s.GiveSubjectSlug(typ, "kite", "Another Name"); err != nil || slug != "kite-labs" {
			t.Fatalf("%s: the slug changed to %q %v", typ, slug, err)
		}
		if slug, err := s.GiveSubjectSlug(typ, "other", "Kite Labs"); err != nil || slug != "kite-labs-2" {
			t.Fatalf("%s: a namesake got %q %v", typ, slug, err)
		}
		if err := s.AddSubjectAlias(typ, "kite", "The Kites"); err != nil {
			t.Fatal(err)
		}
		if ids, err := s.SubjectsByAlias(typ, "the  KITES"); err != nil || !slices.Equal(ids, []string{"kite"}) {
			t.Fatalf("%s: %v %v", typ, ids, err)
		}
		if got, err := s.SubjectAliases(typ, "kite"); err != nil || !slices.Equal(got, []string{"The Kites"}) {
			t.Fatalf("%s: %v %v", typ, got, err)
		}
	}
	if ok, err := s.RemoveSubjectAlias(SubjectTopic, "kite", "the kites"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ids, _ := s.SubjectsByAlias(SubjectTopic, "The Kites"); len(ids) != 0 {
		t.Fatalf("a removed name still names %v", ids)
	}
	if ids, _ := s.SubjectsByAlias(SubjectGroup, "The Kites"); len(ids) != 1 {
		t.Fatalf("a name removed from a topic left the group: %v", ids)
	}
}

// A person is made and named through the directory of people alone, and a type
// nobody knows has no rows.
func TestOnlyKnownTypesButPeopleAreWrittenAsSubjects(t *testing.T) {
	s := newTestStore(t)
	for _, typ := range []string{SubjectPerson, "", "planet"} {
		if _, err := s.GiveSubjectSlug(typ, "x", "Xan"); !errors.Is(err, ErrSubjectType) {
			t.Errorf("%q was given a slug: %v", typ, err)
		}
		if err := s.AddSubjectAlias(typ, "x", "Xan"); !errors.Is(err, ErrSubjectType) {
			t.Errorf("%q was given a name: %v", typ, err)
		}
	}
	if err := s.AddSubjectAlias(SubjectCompany, "nobody", "Ghost"); !errors.Is(err, ErrNoSubject) {
		t.Errorf("a name for no subject: %v", err)
	}
}

func TestUnresolvedNamesAreCountedByType(t *testing.T) {
	s := newTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, typ := range []string{SubjectProject, SubjectProject, SubjectTopic, SubjectPerson} {
		if err := s.CountUnresolvedSubject(typ, "Kite", "facts/projects/kite.md", at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.UnresolvedSubjects(SubjectProject)
	if err != nil || len(got) != 1 || got[0].Key != "kite" || got[0].Seen != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	// People's names are in the list the operator already has.
	if people, _ := s.UnresolvedNames(); len(people) != 1 || people[0].Seen != 1 {
		t.Fatalf("%+v", people)
	}
	if err := s.ForgetUnresolvedSubject(SubjectProject, "kite"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.UnresolvedSubjects(SubjectProject); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if got, _ := s.UnresolvedSubjects(SubjectTopic); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestWhatSubjectsAreSeededFrom(t *testing.T) {
	s := newTestStore(t)
	p := newPerson(t, s, "Omar Haddad", "colleague")
	q := newPerson(t, s, "Priya Nair", "colleague")
	for _, id := range []string{p.ID, q.ID} {
		if err := s.AddPersonCompany(id, "Contoso"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.CompanyNames(); err != nil || !slices.Equal(got, []string{"Contoso"}) {
		t.Fatalf("%v %v", got, err)
	}
	if err := s.SaveOrgProfile(OrgProfile{Org: "northwind", Name: "Northwind Ltd"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.OrgNames(); err != nil || len(got) != 1 || got["northwind"] != "Northwind Ltd" {
		t.Fatalf("%v %v", got, err)
	}
	err := s.WorkTx(func(tx *WorkTx) error {
		for i, r := range []WorkRefRow{
			{Kind: "pr", Ref: "contoso/kite#12", How: "seen"},
			{Kind: "pr", Ref: "contoso/kite#13", How: "seen"},
			{Kind: "pr", Ref: "contoso/made-up#1", How: "judged"}, // a model's reading is no proof of a repository
			{Kind: "task", Ref: "contoso/task#1", How: "seen"},
		} {
			r.Boundary, r.ItemID, r.Hash = "contoso", "w1", string(rune('a'+i))
			r.Rev = 1
			if err := tx.PutRef(r, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.PullRequestRepos(); err != nil || !slices.Equal(got, []string{"contoso/kite"}) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestASlugIsPlain(t *testing.T) {
	s := newTestStore(t)
	for name, want := range map[string]string{"Omar Haddad": "omar-haddad", "Ómar  Haddad": "omar-haddad", "omar-haddad-2": "omar-haddad-2", "...": ""} {
		if got := PlainSlug(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
	plain := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	seen := map[string]string{}
	for _, name := range []string{"राम", "Ольга", "Ольга Иванова", "李雷", "Łukasz", "Lukasz", "Ольга Kite"} {
		got := PlainSlug(name)
		if !plain.MatchString(got) || got != PlainSlug(got) || got != PlainSlug(strings.ReplaceAll(AliasKey(name), " ", "-")) {
			t.Errorf("%q: %q", name, got)
		}
		if other, taken := seen[got]; taken {
			t.Errorf("%q and %q are both %q", name, other, got)
		}
		seen[got] = name
	}
	p := newPerson(t, s, "Ольга Иванова", "colleague")
	if slug, err := s.GivePersonSlug(p.ID, p.Name); err != nil || slug != PlainSlug(p.Name) {
		t.Errorf("%q %v", slug, err)
	}
	// The operator's slug is nobody else's.
	q := newPerson(t, s, "Operator", "colleague")
	if slug, err := s.GivePersonSlug(q.ID, q.Name); err != nil || slug != "operator-2" {
		t.Errorf("%q %v", slug, err)
	}
}

func TestSubjectsRevChangesWithEveryChange(t *testing.T) {
	s := newTestStore(t)
	p := newPerson(t, s, "Omar Haddad", "colleague")
	rev := s.SubjectsRev()
	h := PersonHandle{PersonID: p.ID, Channel: "slack", ID: "U1", Verified: "test"}
	for name, do := range map[string]func() error{
		"person":  func() error { _, err := s.CreatePerson(Person{Name: "Bo", Role: "outsider"}); return err },
		"role":    func() error { return s.SetPersonRole(p.ID, "outsider") },
		"company": func() error { return s.AddPersonCompany(p.ID, "Contoso") },
		"slug":    func() error { _, err := s.GiveSubjectSlug(SubjectCompany, "contoso", "Contoso"); return err },
		"alias":   func() error { return s.AddPersonAlias(p.ID, "OH") },
		"unalias": func() error { _, err := s.RemovePersonAlias(p.ID, "OH"); return err },
		"handle":  func() error { return s.LinkHandle(h) },
	} {
		if err := do(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if now := s.SubjectsRev(); now == rev {
			t.Errorf("%s changed nothing", name)
		} else {
			rev = now
		}
	}
	if _, err := s.Subjects(); err != nil || s.SubjectsRev() != rev {
		t.Errorf("reading changed it: %v", err)
	}
}

// A hash with a run of digits would read as a phone number, which names no
// folder: no name's own slug may be refused for that.
func TestAHashedSlugIsNoNumber(t *testing.T) {
	s := newTestStore(t)
	for i := range 2000 {
		name := "Ольга " + strings.Repeat("я", i%40) + string(rune('а'+i%32)) + string(rune('а'+i/32%32))
		if slug := PlainSlug(name); HoldsNumber(slug) || folderName(slug, nil) != slug {
			t.Fatalf("%q: %q names no folder", name, slug)
		}
	}
	p := newPerson(t, s, "Ольга Иванова", "colleague")
	would, err := s.WouldPersonSlug(p.ID, p.Name)
	rev := s.SubjectsRev()
	if err != nil || would != PlainSlug(p.Name) {
		t.Fatalf("%q %v", would, err)
	}
	if _, err := s.WouldPersonSlug(p.ID, p.Name); err != nil || s.SubjectsRev() != rev {
		t.Errorf("working a slug out counts as a change: %v", err)
	}
	if slug, err := s.GivePersonSlug(p.ID, p.Name); err != nil || slug != would || s.SubjectsRev() == rev {
		t.Errorf("%q %v", slug, err)
	}
	if slug, has, err := s.PersonSlug(p.ID); err != nil || !has || slug != would {
		t.Errorf("%q %v %v", slug, has, err)
	}
	if err := s.LinkHandle(PersonHandle{PersonID: p.ID, Channel: "whatsapp", ID: "15550001111", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE subject_slugs SET slug = '15550001111' WHERE id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Subjects(); err != nil || len(got) != 0 {
		t.Errorf("a folder named by a number is a subject: %+v %v", got, err)
	}
}
