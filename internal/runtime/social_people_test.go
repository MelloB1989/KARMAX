package runtime

import (
	"path/filepath"
	"slices"
	"testing"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// A person whose notes live in a folder is still a name no public post may
// carry: by the folder, and with the switch on by every name the directory
// of people knows, an alias too. The flat layout still counts.
func TestAPersonKnownOnlyByAFolderIsStillForbidden(t *testing.T) {
	for path, want := range map[string]string{
		"facts/people/omar-haddad/profile.md":            "omar haddad",
		"facts/people/omar-haddad/rules.md#2026-12-01-x": "omar haddad",
		"facts/people/omar.md":                           "omar",
		"facts/projects/kite.md":                         "kite",
	} {
		if got := subjectOf(path); got != want {
			t.Errorf("subjectOf(%q) = %q, want %q", path, got, want)
		}
	}

	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := db.CreatePerson(store.Person{Name: "Zubair Qadri", Role: "outsider"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddPersonAlias(p.ID, "Zubi bhai"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "off")
	if got := newForbiddenNames(db, zap.NewNop()).List(); slices.Contains(got, "Zubi bhai") {
		t.Fatalf("off already reads the directory: %v", got)
	}
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "on")
	got := newForbiddenNames(db, zap.NewNop()).List()
	for _, n := range []string{"Zubair Qadri", "Zubi bhai"} {
		if !slices.Contains(got, n) {
			t.Errorf("%q may be posted: %v", n, got)
		}
	}
}
