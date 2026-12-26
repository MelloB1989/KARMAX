package memory

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A command adds people through a store of its own, so the daemon's table is
// not told: it is read again within tableFor.
func TestPeopleImportedByAnotherProcessAreKnownWithoutARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	open := func() *store.Store {
		s, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	daemon, command, at := open(), open(), time.Now()
	reg := &StoreSubjects{DB: daemon, People: StoreRegister{DB: daemon}, now: func() time.Time { return at }}
	if _, ok := reg.Slug(SubjectPerson, "Omar Haddad"); ok {
		t.Fatal("known before anybody was added")
	}
	err := command.ImportPeople(func([]store.KnownPerson) ([]store.PersonImport, error) {
		return []store.PersonImport{{Person: store.Person{Name: "Omar Haddad", Role: "outsider"}, Slug: "omar-haddad",
			Handles: []store.PersonHandle{{Channel: "slack", ID: "U0100001"}}}}, nil
	}, func([]store.ImportedPerson) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := daemon.HandleOwner("slack", "", "U0100001"); err != nil || !ok {
		t.Fatalf("a handle is not known at once: %v", err)
	}
	at = at.Add(tableFor)
	if slug, ok := reg.Slug(SubjectPerson, "Omar Haddad"); !ok || slug != "omar-haddad" {
		t.Fatalf("not known after %v: %q", tableFor, slug)
	}
}
