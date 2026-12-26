package memory

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func subjectStore(t *testing.T) (*store.Store, StoreSubjects) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, StoreSubjects{DB: db, People: StoreRegister{DB: db}}
}

func addPerson(t *testing.T, db *store.Store, name string, companies ...string) string {
	t.Helper()
	p, err := db.CreatePerson(store.Person{Name: name, Role: "colleague"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range companies {
		if err := db.AddPersonCompany(p.ID, c); err != nil {
			t.Fatal(err)
		}
	}
	return p.ID
}

func addSubject(t *testing.T, db *store.Store, typ, id string, names ...string) {
	t.Helper()
	if _, err := db.GiveSubjectSlug(typ, id, names[0]); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := db.AddSubjectAlias(typ, id, n); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSubjectsOfTheStore(t *testing.T) {
	db, reg := subjectStore(t)
	omar := addPerson(t, db, "Omar Haddad")
	addPerson(t, db, "Priya Nair")
	addPerson(t, db, "Priya Nair")
	if err := db.LinkHandle(store.PersonHandle{PersonID: omar, Channel: "slack", ID: "U1", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	addSubject(t, db, store.SubjectCompany, "contoso", "Contoso")
	addSubject(t, db, store.SubjectProject, "contoso/kite", "kite", "contoso/kite")
	addSubject(t, db, store.SubjectProject, "contoso/site", "site")
	addSubject(t, db, store.SubjectProject, "northwind/site", "site")
	addSubject(t, db, store.SubjectGroup, "g1", "Launch Crew")
	addSubject(t, db, store.SubjectTopic, "tea", "Tea", "chai")
	fromOmar := Source{Channel: "slack", Person: "U1"}
	for _, c := range []struct {
		name       string
		e          MemoryEntry
		subject    string
		typ        string
		unresolved string
	}{
		{"a person by full name", MemoryEntry{Tags: []string{"omar haddad"}}, "person:omar-haddad", "person", ""},
		{"a first name alone is nobody", MemoryEntry{Tags: []string{"Omar"}}, "topic:omar", "", "Omar"},
		{"a first name in their own chat is them", MemoryEntry{Tags: []string{"Omar"}, Source: fromOmar}, "person:omar-haddad", "person", ""},
		{"a note that names nobody is about who wrote it", MemoryEntry{Content: "is on leave", Category: "relationship", Source: fromOmar}, "person:omar-haddad", "person", ""},
		{"a preference that names nobody is not", MemoryEntry{Content: "short answers", Category: "preference", Source: fromOmar}, "topic:short", "", ""},
		{"two people of one name are nobody", MemoryEntry{Tags: []string{"Priya Nair"}}, "topic:priya-nair", "", "Priya Nair"},
		{"a company", MemoryEntry{Tags: []string{"contoso"}}, "company:contoso", "company", ""},
		{"a project by its full name", MemoryEntry{Tags: []string{"Contoso/Kite"}}, "project:kite", "project", ""},
		{"two projects of one name are none", MemoryEntry{Tags: []string{"site"}, Category: "project"}, "topic:site", "", "site"},
		{"a group goes as a topic: GitLoom has no groups", MemoryEntry{Tags: []string{"launch crew"}}, "topic:group-launch-crew", "group", ""},
		{"a topic by another name", MemoryEntry{Tags: []string{"Chai"}}, "topic:tea", "topic", ""},
		{"already placed in a folder", MemoryEntry{Tags: []string{"whatever"}, Person: "omar-haddad"}, "person:omar-haddad", "person", ""},
	} {
		r := recordOf(c.e, reg)
		if c.name == "a preference that names nobody is not" {
			c.subject = "topic:" + subjectOf(c.e)
		}
		if r.Subject != c.subject || r.Type != c.typ || r.Known != (c.typ != "") || r.Unresolved != c.unresolved {
			t.Errorf("%s: got %s type=%q known=%v unresolved=%q", c.name, r.Subject, r.Type, r.Known, r.Unresolved)
		}
	}
}

// One person is one subject: the one whose folder their notes go to.
func TestAPersonsSubjectIsTheirFolder(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsShadow)
	r.person("a", "Omar Haddad", nil, "slack:U1")
	r.person("b", "Omar Farouk", nil, "slack:U2")
	r.alias("a", "Omar bhai")
	r.alias("b", "Omar bhai")
	reg := StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}}
	dirs := &peopleDirs{mode: PeopleDirsOn, reg: StoreRegister{DB: r.db}, log: zap.NewNop(), now: time.Now}
	placed := 0
	for _, tag := range []string{"Omar Haddad", "Omar", "Omar bhai", "omar ji", "Farouk", ""} {
		for _, from := range []string{"", "U1", "U2"} {
			for _, cat := range []string{"relationship", "context"} {
				e := MemoryEntry{Content: "likes long walks", Category: cat, Source: Source{Channel: "slack", Person: from}}
				if tag != "" {
					e.Tags = []string{tag}
				}
				got, want := recordOf(e, reg), e
				dirs.place(&want)
				if want.Person != "" {
					placed++
				}
				if subject := got.Subject; want.Person != "" && subject != "person:"+want.Person || want.Person == "" && got.Type == SubjectPerson {
					t.Errorf("%q from %q (%s): subject %s, folder %q", tag, from, cat, subject, want.Person)
				}
			}
		}
	}
	if placed == 0 {
		t.Fatal("no note had a folder: nothing was compared")
	}
}

func TestSeedingSubjects(t *testing.T) {
	db, reg := subjectStore(t)
	addPerson(t, db, "Omar Haddad", "Contoso")
	addPerson(t, db, "Priya Nair", "Northwind Ltd", "contoso")
	if err := db.SaveOrgProfile(store.OrgProfile{Org: "northwind", Name: "Northwind Ltd"}); err != nil {
		t.Fatal(err)
	}
	err := db.WorkTx(func(tx *store.WorkTx) error {
		for i, ref := range []string{"contoso/kite#1", "contoso/kite#2", "contoso/site#1", "northwind/site#4"} {
			if err := tx.PutRef(store.WorkRefRow{Boundary: "contoso", Kind: "pr", Hash: string(rune('a' + i)), Ref: ref, ItemID: "w1", How: "seen", Rev: 1}, 0); err != nil {
				return err
			}
		}
		// The map: a company somebody is of, and the operator's private life.
		for i, b := range []string{"contoso", "contoso", "home", "self", "island-0011", ""} {
			if err := tx.PutMapped(store.WorkMapRow{Hash: string(rune('a' + i)), Ref: string(rune('a' + i)), Boundary: b, Rev: 1}, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []Seeded{{Companies: 2, Projects: 4, Boundaries: 1}, {Boundaries: 1}} { // again makes nothing
		got, err := reg.Seed(context.Background(), []string{"Contoso/Lamp", "contoso/*", "not-a-repo"})
		if err != nil || got != want {
			t.Fatalf("seeded %+v %v, want %+v", got, err, want)
		}
		if r := recordOf(MemoryEntry{Content: "the boiler is serviced", Tags: []string{"home"}}, reg); r.Subject != "topic:home" || r.Known {
			t.Errorf("the private boundary is a subject: %+v", r)
		}
		for _, c := range []struct{ typ, name, slug string }{
			{SubjectCompany, "Contoso", "contoso"},
			{SubjectCompany, "northwind", "northwind"},
			{SubjectCompany, "Northwind Ltd", "northwind"},
			{SubjectCompany, "home", ""},
			{SubjectProject, "kite", "kite"},
			{SubjectProject, "contoso/kite", "kite"},
			{SubjectProject, "northwind/site", "site-2"},
			{SubjectProject, "site", ""}, // two repositories have the name
			{SubjectProject, "lamp", "lamp"},
			{SubjectProject, "not-a-repo", ""},
			{SubjectProject, "*", ""},
		} {
			if got, ok := reg.Slug(c.typ, c.name); got != c.slug || ok != (c.slug != "") {
				t.Errorf("%s %q is %q %v, want %q", c.typ, c.name, got, ok, c.slug)
			}
		}
	}
	// A name taken away stays away.
	if _, err := db.RemoveSubjectAlias(SubjectProject, "contoso/kite", "kite"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Seed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Slug(SubjectProject, "kite"); ok {
		t.Error("a name taken away from a project came back")
	}
}

// slowSubjects answers only once let go.
type slowSubjects struct {
	SubjectRegister
	let chan struct{}
}

func (s slowSubjects) Slug(typ, name string) (string, bool) {
	<-s.let
	return s.SubjectRegister.Slug(typ, name)
}

// The register is asked beside the save: a slow one holds nothing up, and
// what it did not know is counted after the save.
func TestTheRegisterDoesNotHoldUpASave(t *testing.T) {
	var seen checkRequest
	var calls atomic.Int32
	srv := fakeCheck(t, 200, FactCheck{Verdict: CheckNew}, &seen, &calls)
	db, reg := subjectStore(t)
	addSubject(t, db, store.SubjectCompany, "contoso", "Contoso")
	sh := newFactShadow(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"}, zap.NewNop())
	let := make(chan struct{})
	m := &Manager{factShadow: sh, subjects: slowSubjects{reg, let}}

	begun := time.Now()
	for _, e := range []MemoryEntry{
		{Content: "opened an office", Tags: []string{"Contoso"}},
		{Content: "is late", Category: "project", Tags: []string{"Lamp"}},
		{Content: "is late", Category: "people", Tags: []string{"Zed"}},
	} {
		m.shadowStart(e)(Saved{State: SaveStored}, nil)
	}
	if took := time.Since(begun); took > time.Second {
		t.Errorf("the saves waited %s for the register", took)
	}
	close(let)
	waitIdle(t, sh)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	for k, want := range map[string]int64{"subject=known": 1, "known=company": 1, "subject=topic": 2, "unresolved": 2} {
		if sh.counts[k] != want {
			t.Errorf("%s=%d, want %d (%v)", k, sh.counts[k], want, sh.counts)
		}
	}
	for typ, name := range map[string]string{SubjectProject: "Lamp", SubjectPerson: "Zed"} {
		got, err := db.UnresolvedSubjects(typ)
		if err != nil || len(got) != 1 || got[0].Name != name || got[0].Seen != 1 || got[0].LastPath == "" {
			t.Errorf("unresolved %s: %+v %v", typ, got, err)
		}
	}
}

// With people's folders switched on they count a person nobody knows, so the
// fact check does not count the same note again; and the factory gives the
// register to every manager.
func TestAnUnknownPersonIsCountedOnce(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsShadow)
	t.Setenv("KARMAX_MEMORY_RECONCILE", "1") // only compared saves are checked
	var seen checkRequest
	var calls atomic.Int32
	srv := fakeCheck(t, 200, FactCheck{Verdict: CheckNew}, &seen, &calls)
	r.f.UseSubjects(StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}})
	r.m.factShadow = newFactShadow(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"}, zap.NewNop())
	r.save(MemoryEntry{Content: "Zed plays chess", Category: "relationship", Tags: []string{"Zed"}})
	waitIdle(t, r.m.factShadow)
	if calls.Load() != 1 {
		t.Fatalf("%d checks, want 1", calls.Load())
	}
	got, err := r.db.UnresolvedNames()
	if err != nil || len(got) != 1 || got[0].Seen != 1 {
		t.Errorf("%+v %v", got, err)
	}
}
