package store

import (
	"path/filepath"
	"slices"
	"testing"

	"go.uber.org/zap"
)

// A release can be taken back: the one before it knows nothing of these
// tables, opens the database all the same, and leaves them as they are.
func TestAnOlderReleaseOpensTheDatabaseAndLeavesTheOutboxAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	open := func() *Store {
		t.Helper()
		s, err := New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	row := MemoryOutboxRow{ID: "mo_1", Namespace: "ns", AgentID: "a", Path: "facts/a.md", Kind: "fact", Seq: 1,
		Entry: `{"content":"One."}`, Old: "[]", Status: OutboxPending, CreatedAt: 1}
	src := []MemorySourceRow{{ID: "s1", Namespace: "ns", Doc: "d", Fact: "f", Audience: "operator", Source: "{}", At: 1}}
	if err := s.AddMemoryOutbox(row, nil, src, nil, nil); err != nil {
		t.Fatal(err)
	}
	s.Close()

	now := migrations
	defer func() { migrations = now }()
	migrations = slices.DeleteFunc(slices.Clone(now), func(stmt string) bool { return slices.Contains(outboxMigrations, stmt) })
	if len(migrations) != len(now)-len(outboxMigrations) {
		t.Fatal("this is not the older release's list")
	}
	s = open()
	if err := s.InsertMemoryEntry(StoredMemoryEntry{ID: "e1", AgentID: "a", Namespace: "ns", Role: "user", Content: "Two."}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	migrations = now
	s = open()
	defer s.Close()
	held, err := s.HeldMemory("ns")
	if err != nil || len(held) != 1 || held[0].ID != "mo_1" {
		t.Errorf("queued = %+v, %v", held, err)
	}
	if got, err := s.MemorySources([]string{"d"}); err != nil || len(got) != 1 {
		t.Errorf("sources = %+v, %v", got, err)
	}
	if got, err := s.ListMemoryEntries("ns", 5); err != nil || len(got) != 1 {
		t.Errorf("entries = %+v, %v", got, err)
	}
}
