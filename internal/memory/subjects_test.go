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

func subjectStore(t *testing.T) (*store.Store, *StoreSubjects) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, &StoreSubjects{DB: db, People: StoreRegister{DB: db}}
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
		{"a note about he or she that names nobody is about who wrote it", MemoryEntry{Content: "He is on leave", Category: "relationship", Source: fromOmar}, "person:omar-haddad", "person", ""},
		{"a preference that names nobody is not", MemoryEntry{Content: "short answers", Category: "preference", Source: fromOmar}, "", "", ""},
		{"two people of one name are nobody", MemoryEntry{Tags: []string{"Priya Nair"}}, "topic:priya-nair", "", "Priya Nair"},
		{"a company", MemoryEntry{Tags: []string{"contoso"}}, "company:contoso", "company", ""},
		{"a project by its full name", MemoryEntry{Tags: []string{"Contoso/Kite"}}, "project:kite", "project", ""},
		{"two projects of one name are none", MemoryEntry{Tags: []string{"site"}, Category: "project"}, "topic:site", "", "site"},
		{"a group goes as a topic: GitLoom has no groups", MemoryEntry{Tags: []string{"launch crew"}}, "topic:group-launch-crew", "group", ""},
		{"a topic by another name", MemoryEntry{Tags: []string{"Chai"}}, "topic:tea", "topic", ""},
		{"already placed in a folder", MemoryEntry{Tags: []string{"whatever"}, Person: "omar-haddad"}, "person:omar-haddad", "person", ""},
		{"a note that does not say whose it is", MemoryEntry{Content: "is on leave", Category: "relationship", Source: fromOmar}, "", "", ""},
	} {
		r := recordOf(c.e, reg)
		if c.subject == "" {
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
	reg := &StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}}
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
	r.f.UseSubjects(&StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}})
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

func TestTheOperatorIsOneSubject(t *testing.T) {
	db, reg := subjectStore(t)
	reg.Operator = []string{"Quinn", "quinn-dev", "quinn@example.com", "15550001111", ""}
	op, err := db.CreatePerson(store.Person{Name: "Quinn Harper", Role: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LinkHandle(store.PersonHandle{PersonID: op.ID, Channel: "slack", ID: "U0QUINN", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPersonAlias(op.ID, "QH"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Quinn", "quinn ji", "quinn-dev", "Quinn@example.com", "+1 5550001111", "Quinn Harper", "QH", "U0QUINN", "operator", "the operator"} {
		if name == "+1 5550001111" {
			name = "15550001111"
		}
		if r := recordOf(MemoryEntry{Content: "x", Tags: []string{name}}, reg); r.Subject != "person:operator" || r.Type != SubjectPerson {
			t.Errorf("%q is %s", name, r.Subject)
		}
	}
	mine := MemoryEntry{Content: "short answers", Category: "preference", Source: Source{Channel: "slack", Operator: true}}
	if r := recordOf(mine, reg); r.Subject != "person:operator" {
		t.Errorf("their own preference is about %s", r.Subject)
	}
	mine.Category = "context"
	if r := recordOf(mine, reg); r.Known {
		t.Errorf("what they merely said is about %s", r.Subject)
	}
	// Somebody else of the name: it names neither.
	addPerson(t, db, "Quinn")
	if r := recordOf(MemoryEntry{Content: "x", Tags: []string{"Quinn"}}, reg); r.Known || r.Unresolved != "Quinn" {
		t.Errorf("a name of two is %s", r.Subject)
	}
	// Somebody whose first name it is, in their own chat: neither, too.
	zed := addPerson(t, db, "Operator Zed")
	if err := db.LinkHandle(store.PersonHandle{PersonID: zed, Channel: "slack", ID: "U9", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	if r := recordOf(MemoryEntry{Content: "x", Tags: []string{"operator"}, Source: Source{Channel: "slack", Person: "U9"}}, reg); r.Known {
		t.Errorf("a name of two is %s", r.Subject)
	}
}

func TestANameWithNoLatinLetters(t *testing.T) {
	db, reg := subjectStore(t)
	olga := addPerson(t, db, "Ольга Иванова")
	slug := store.PlainSlug("Ольга Иванова")
	if r := recordOf(MemoryEntry{Content: "x", Tags: []string{"Ольга Иванова"}}, reg); r.Subject != "person:"+slug || !r.Known {
		t.Errorf("%+v", r)
	}
	// A folder given before slugs were plain is the same subject.
	if _, err := db.DB().Exec(`UPDATE subject_slugs SET slug = 'ольга-иванова' WHERE id = ?`, olga); err != nil {
		t.Fatal(err)
	}
	reg.table = nil
	if r := recordOf(MemoryEntry{Content: "x", Tags: []string{"Ольга Иванова"}}, reg); r.Subject != "person:"+slug {
		t.Errorf("%+v", r)
	}
	// Nobody known: a topic of that name, counted, and not of the note's words.
	if r := recordOf(MemoryEntry{Content: "likes tea", Tags: []string{"李雷"}}, reg); r.Subject != "topic:"+store.PlainSlug("李雷") || r.Unresolved != "李雷" {
		t.Errorf("%+v", r)
	}
	// And never about whoever wrote it.
	if err := db.LinkHandle(store.PersonHandle{PersonID: olga, Channel: "slack", ID: "U1", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	e := MemoryEntry{Content: "likes tea", Category: "relationship", Tags: []string{"李雷"}, Source: Source{Channel: "slack", Person: "U1"}}
	if r := recordOf(e, reg); r.Known {
		t.Errorf("%+v", r)
	}
	dirs := &peopleDirs{mode: PeopleDirsOn, reg: StoreRegister{DB: db}, log: zap.NewNop(), now: time.Now}
	if dirs.place(&e); e.Person != "" {
		t.Errorf("filed with the sender: %q", e.Person)
	}
}

func TestWhatTheWriterSaidOfARecord(t *testing.T) {
	db, reg := subjectStore(t)
	addSubject(t, db, store.SubjectCompany, "kite", "Kite")
	addSubject(t, db, store.SubjectProject, "contoso/kite", "kite")
	e := MemoryEntry{Content: "is live", Category: "context", Tags: []string{"status"}, Record: RecordHint{Subject: "Kite", Type: SubjectProject, Kind: "state", Field: "status"}}
	if r := recordOf(e, reg); r.Subject != "project:kite" || r.Kind != "state" || r.Field != "status" {
		t.Errorf("%+v", r)
	}
	e.Record.Type = ""
	if r := recordOf(e, reg); r.Known || r.Unresolved != "Kite" {
		t.Errorf("one of two by a guess: %+v", r)
	}
	e.Record = RecordHint{}
	e.Category = "preference"
	if r := recordOf(e, reg); r.Kind != "preference" || r.Field != "" {
		t.Errorf("not by rule: %+v", r)
	}
}

// The table is loaded once for many records, and again when something changed
// here, or after a while for what another process changed.
func TestSubjectsAreReadFromMemory(t *testing.T) {
	db, reg := subjectStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return at }
	addPerson(t, db, "Omar Haddad")
	about := func(name string) bool { return recordOf(MemoryEntry{Content: "x", Tags: []string{name}}, reg).Known }
	about("Omar Haddad")
	was := reg.table
	for range 5 {
		if !about("Omar Haddad") || about("Lamp") {
			t.Fatal("wrong answers")
		}
	}
	if reg.table != was {
		t.Error("the table was loaded again though nothing changed")
	}
	addSubject(t, db, store.SubjectTopic, "lamp", "Lamp")
	if !about("Lamp") {
		t.Error("a change here is not seen")
	}
	for _, q := range []string{`INSERT INTO subject_slugs (type, id, slug) VALUES ('topic', 'tea', 'tea')`,
		`INSERT INTO subject_aliases (type, id, alias_key, alias) VALUES ('topic', 'tea', 'tea', 'Tea')`} {
		if _, err := db.DB().Exec(q); err != nil { // as another process would
			t.Fatal(err)
		}
	}
	if about("Tea") {
		t.Error("the store was asked although the table is fresh")
	}
	at = at.Add(tableFor)
	if !about("Tea") {
		t.Error("another process's change is never seen")
	}
}

// The rules of people's folders hold for subjects: no folder is given, a first
// name two people have names neither, and a number is no folder.
func TestASubjectFollowsTheFoldersRules(t *testing.T) {
	db, reg := subjectStore(t)
	reg.Operator = []string{"Quinn"}
	omar := addPerson(t, db, "Omar Haddad")
	about := func(name string) FactRecord { return recordOf(MemoryEntry{Content: "x", Tags: []string{name}}, reg) }
	if r := about("Omar Haddad"); r.Subject != "person:omar-haddad" || !r.Known {
		t.Errorf("%+v", r)
	}
	if slug, has, _ := db.PersonSlug(omar); has {
		t.Errorf("a record gave a folder: %q", slug)
	}
	if err := db.AddPersonAlias(omar, "Omar"); err != nil {
		t.Fatal(err)
	}
	if r := about("Omar"); r.Subject != "person:omar-haddad" {
		t.Errorf("an alias only one has: %+v", r)
	}
	if r := about("Quinn"); r.Subject != "person:operator" {
		t.Errorf("%+v", r)
	}
	addPerson(t, db, "Omar Farouk")
	addPerson(t, db, "Quinn Baker")
	if r := about("Quinn"); r.Known || r.Unresolved != "Quinn" {
		t.Errorf("a first name of two: %+v", r)
	}
	if r := about("Omar"); r.Subject != "person:omar-haddad" {
		t.Errorf("a first name of two that one was given: %+v", r)
	}
	if _, err := db.RemovePersonAlias(omar, "Omar"); err != nil {
		t.Fatal(err)
	}
	if r := about("Omar"); r.Known || r.Unresolved != "Omar" {
		t.Errorf("a first name of two: %+v", r)
	}
	if _, err := db.DB().Exec(`INSERT INTO subject_slugs (type, id, slug) VALUES ('person', ?, '15550001111')`, omar); err != nil {
		t.Fatal(err)
	}
	reg.table = nil
	if r := about("Omar Haddad"); r.Subject != "person:omar-haddad" {
		t.Errorf("a folder named by a number is used: %+v", r)
	}
}
