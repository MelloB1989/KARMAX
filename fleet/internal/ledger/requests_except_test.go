package ledger

import (
	"path/filepath"
	"slices"
	"testing"
)

// A ledger of before has no except_people: its requests are read as they were, and a new one keeps its own.
func TestAnOldLedgerGainsWhoIsExcepted(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	add := func(db *DB, r Request) int64 {
		t.Helper()
		r.Kind, r.Title, r.State, r.Created = "question", "x", RequestOpen, t0
		id, _, err := db.AddRequest(r, 0, "question", t0)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := add(db, Request{Key: "old"})
	if _, err := db.sql.Exec(`ALTER TABLE requests DROP COLUMN except_people`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if r, err := db.Request(old); err != nil || r.Except != nil {
		t.Fatalf("%+v %v", r, err)
	}
	want := []string{"ada@example.com", "bob@example.org"}
	if r, err := db.Request(add(db, Request{Key: "new", Except: want})); err != nil || !slices.Equal(r.Except, want) {
		t.Fatalf("%+v %v", r, err)
	}
}
