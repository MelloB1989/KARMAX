package memory

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// The operator is configured by a first name. Somebody the directory does not
// know, of the same first name, is what a note from their chat is about.
func TestR12AStrangerOfTheOperatorsNameIsNotTheOperator(t *testing.T) {
	_, reg := subjectStore(t)
	reg.Operator = []string{"Quinn", "quinn-dev"}
	stranger := Source{Channel: "whatsapp", Person: "zed@s.whatsapp.net", Chat: "zed@s.whatsapp.net", Direct: true}
	for _, e := range []MemoryEntry{
		{Content: "Quinn is moving to another city", Category: "relationship", Tags: []string{"Quinn"}, Source: stranger},
		{Content: "The operator of the crane is ill", Category: "context", Tags: []string{"operator"}, Source: stranger},
	} {
		if r := recordOf(e, reg); r.Subject == "person:operator" {
			t.Errorf("%q from somebody unknown is %s, known %v", e.Tags[0], r.Subject, r.Known)
		}
	}
	// What must stay so.
	for _, e := range []MemoryEntry{
		{Content: "likes tea", Category: "preference", Source: stranger},
		{Content: "is ill", Category: "relationship", Source: stranger},
		{Content: "likes tea", Category: "preference", Tags: []string{"person:operator"}, Source: stranger},
	} {
		if r := recordOf(e, reg); r.Subject == "person:operator" {
			t.Errorf("names nobody: %+v", r)
		}
	}
}

// Who else says "operator", and whom an unknown sender's one word names.
func TestWhoMayMeanTheOperator(t *testing.T) {
	db, reg := subjectStore(t)
	reg.Operator = []string{"Quinn"}
	op, err := db.CreatePerson(store.Person{Name: "Quinn Harper", Role: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	omar := addPerson(t, db, "Omar Haddad")
	if err := db.AddPersonAlias(omar, "Omar"); err != nil {
		t.Fatal(err)
	}
	for id, handle := range map[string]string{op.ID: "U0QUINN", omar: "U0OMAR"} {
		if err := db.LinkHandle(store.PersonHandle{PersonID: id, Channel: "slack", ID: handle, Verified: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	known, unknown := Source{Channel: "slack", Person: "U0OMAR"}, Source{Channel: "slack", Person: "U0ZED"}
	theirs, mine := Source{Channel: "slack", Person: "U0QUINN"}, Source{Channel: "slack", Person: "U0QUINN", Operator: true}
	for _, c := range []struct {
		name string
		from Source
		want string // "" is nobody known
	}{
		{"operator", mine, "person:operator"},
		{"operator", theirs, "person:operator"},
		{"operator", Source{}, "person:operator"},
		{"operator", known, ""},
		{"the operator", known, ""},
		{"operator", unknown, ""},
		{"Quinn", known, "person:operator"},
		{"Quinn", unknown, ""},
		{"Quinn ji", unknown, ""},
		{"Quinn Harper", unknown, "person:operator"},
		{"Omar", mine, "person:omar-haddad"},
		{"Omar", known, "person:omar-haddad"},
		{"Omar", unknown, ""},
		{"Omar Haddad", unknown, "person:omar-haddad"},
	} {
		r := recordOf(MemoryEntry{Content: "x", Tags: []string{c.name}, Source: c.from}, reg)
		if got := r.Subject; r.Known && got != c.want || !r.Known && c.want != "" || !r.Known && r.Unresolved != c.name {
			t.Errorf("%q from %q (operator %v) is %s, known %v; want %q", c.name, c.from.Person, c.from.Operator, got, r.Known, c.want)
		}
	}
}

// A pass of seeding cut off between the slug and its names (a restart, a busy
// database) is made whole by the next.
func TestR12ASeedCutOffIsMadeWhole(t *testing.T) {
	db, reg := subjectStore(t)
	addPerson(t, db, "Omar Haddad", "Contoso")
	if _, err := db.DB().Exec(`CREATE TRIGGER cut BEFORE INSERT ON subject_aliases BEGIN SELECT RAISE(ABORT, 'cut off'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Seed(context.Background(), nil); err == nil {
		t.Fatal("the seed was not cut off")
	}
	if _, err := db.DB().Exec(`DROP TRIGGER cut`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := reg.Seed(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if slug, ok := reg.Slug(SubjectCompany, "Contoso"); !ok {
		t.Errorf("the company is never found again: %q", slug)
	}
}

// A person a writer named as one, in a category that is not about people, is
// not counted by the folders, and so by the fact check; one of a note about a
// person by the folders alone.
func TestR12AnUnknownPersonOfAnotherCategoryIsCounted(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsShadow)
	t.Setenv("KARMAX_MEMORY_FACTCHECK", "fields")
	t.Setenv("KARMAX_MEMORY_RECONCILE", "1") // only compared saves are checked
	var seen checkRequest
	var calls atomic.Int32
	srv := fakeCheck(t, 200, FactCheck{Verdict: CheckNew}, &seen, &calls)
	r.f.UseSubjects(&StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}})
	r.m.factShadow = newFactShadow(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"}, zap.NewNop())
	person := RecordOf("", "", RecordHints{SubjectType: "person"})
	named := person
	named.Subject = "Yara"
	for _, e := range []MemoryEntry{
		{Content: "Zed will send the plan", Category: "context", Tags: []string{"Zed"}, Record: person},
		{Content: "Wim plays chess", Category: "relationship", Tags: []string{"Wim"}, Record: person},
		{Content: "Yara sings", Category: "relationship", Record: named}, // no tag for the folders to go by
	} {
		r.save(e)
		waitIdle(t, r.m.factShadow)
	}
	got, err := r.db.UnresolvedNames()
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, u := range got {
		n[u.Name] = u.Seen
	}
	if len(n) != 3 || n["Zed"] != 1 || n["Wim"] != 1 || n["Yara"] != 1 {
		t.Errorf("counted %v, want each once", n)
	}
}

// Readers never see an answer older than a change this process finished.
func TestR12TheTableUnderManyWriters(t *testing.T) {
	db, reg := subjectStore(t)
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 15 {
				id := fmt.Sprintf("w%d-%c", w, 'a'+i)
				if _, err := db.GiveSubjectSlug(store.SubjectTopic, id, id); err != nil {
					t.Error(err)
					return
				}
				if err := db.AddSubjectAlias(store.SubjectTopic, id, id); err != nil {
					t.Error(err)
					return
				}
				if _, ok := reg.Slug(SubjectTopic, id); !ok {
					t.Errorf("%s is not seen by who wrote it", id)
				}
				if _, err := db.RemoveSubjectAlias(store.SubjectTopic, id, id); err != nil {
					t.Error(err)
				}
				if _, ok := reg.Slug(SubjectTopic, id); ok {
					t.Errorf("%s is still there", id)
				}
			}
		}()
	}
	wg.Wait()
}

// A note extracted from a chat has no Person: it says at most who the other
// person of the chat is, or that the operator wrote it.
func TestR12AnExtractedNoteFromAStrangersChatIsNotTheOperators(t *testing.T) {
	db, reg := subjectStore(t)
	reg.Operator = []string{"Quinn"}
	omar := addPerson(t, db, "Omar Haddad")
	if err := db.LinkHandle(store.PersonHandle{PersonID: omar, Channel: "whatsapp", ID: "111@s.whatsapp.net", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	direct := ChatSource("whatsapp", "", "zed@s.whatsapp.net", "", "", at)
	group := ChatSource("whatsapp", "", "1@g.us", "", "", at)
	stranger, known, mine, mineInGroup := direct, ChatSource("whatsapp", "", "111@s.whatsapp.net", "", "", at), direct, group
	stranger.Writer, known.Writer = "zed@s.whatsapp.net", "111@s.whatsapp.net"
	mine.WriterOperator, mineInGroup.WriterOperator = true, true
	for _, c := range []struct {
		from string
		src  Source
		name string
		want bool // the operator
	}{
		{"a chat that does not say", direct, "Quinn", false},
		{"a chat that does not say", direct, "operator", false},
		{"a stranger", stranger, "Quinn", false},
		{"a stranger", stranger, "operator", false},
		{"a group", group, "Quinn", false},
		{"a group", group, "operator", false},
		{"somebody known", known, "Quinn", true},
		{"somebody known", known, "operator", false},
		{"the operator, to a stranger", mine, "Quinn", false}, // who may be called so too
		{"the operator, to a stranger", mine, "operator", true},
		{"the operator, in a group", mineInGroup, "Quinn", true},
		{"no chat", Source{}, "Quinn", true},
	} {
		r := recordOf(MemoryEntry{Content: "is moving to another city", Category: "relationship", Tags: []string{c.name}, Source: c.src}, reg)
		if got := r.Subject == "person:operator"; got != c.want {
			t.Errorf("%q from %s is %s, known %v", c.name, c.from, r.Subject, r.Known)
		}
	}
}
