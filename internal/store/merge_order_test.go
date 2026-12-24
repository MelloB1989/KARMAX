package store

import (
	"path/filepath"
	"slices"
	"testing"

	"go.uber.org/zap"
)

// A database of the release with lanes and people but without routing, and one
// of the release with routing but without lanes, both open here and keep what
// they held.
func TestDatabasesOfEitherReleaseOpen(t *testing.T) {
	all := migrations
	defer func() { migrations = all }()
	routing := slices.Concat(workRouteMigrations, jevMigrations, selfcareMigrations)
	for name, without := range map[string][]string{"without routing": routing, "without lanes": laneMigrations} {
		path := filepath.Join(t.TempDir(), "k.db")
		migrations = slices.DeleteFunc(slices.Clone(all), func(s string) bool { return slices.Contains(without, s) })
		if len(migrations) != len(all)-len(without) {
			t.Fatalf("%s: this is not the older list", name)
		}
		s, err := New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.InsertMemoryEntry(StoredMemoryEntry{ID: "e1", AgentID: "a", Namespace: "ns", Role: "user", Content: "One."}); err != nil {
			t.Fatal(err)
		}
		s.Close()
		migrations = all
		for range 2 { // the list is replayed on every start
			if s, err = New(path, zap.NewNop()); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got, err := s.ListMemoryEntries("ns", 5); err != nil || len(got) != 1 {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
			if err := s.WorkRead(func(w *WorkTx) error { _, err := w.RoutedAs("x"); return err }); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if _, err := s.AddLaneEvent(LaneEvent{EventID: "l1", AgentID: "a", EventJSON: "{}"}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if _, err := s.ListPeople(); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			s.Close()
		}
	}
	seen := map[string]bool{}
	for _, m := range all {
		if seen[m] {
			t.Errorf("twice in the list: %.80s", m)
		}
		seen[m] = true
	}
}
