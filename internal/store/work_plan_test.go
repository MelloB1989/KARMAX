package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// What runs on every step of the copier and every sweep has to find its rows
// by an index: it shares SQLite's one connection with every turn, and the
// tables grow with all the work there ever was.
func TestWorkQueriesUseIndexes(t *testing.T) {
	st, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	live := []string{"open", "active", "blocked"}
	check := map[string]workStatement{}
	for i, s := range stateCounts {
		check["StateCounts/"+string(rune('a'+i))] = s
	}
	for i, s := range purges(5) {
		check["PurgeWork/"+string(rune('a'+i))] = s
	}
	for name, f := range map[string]WorkItemFilter{
		"owned": {OwnerKinds: []string{"task", "loop"}, Statuses: live}, "told": {Tell: true}, "folding": {Statuses: []string{"folding"}},
	} {
		q, v := f.sql()
		check["Items/"+name] = workStatement{q, v}
	}
	for name, s := range check {
		rows, err := st.db.Query("EXPLAIN QUERY PLAN "+s.q, s.v...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN") {
				t.Errorf("%s reads a whole table: %s\n%s", name, detail, s.q)
			}
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// The counts read the index alone, not the values beside it.
	for _, s := range stateCounts[:2] {
		var detail string
		var n int
		if err := st.db.QueryRow("EXPLAIN QUERY PLAN "+s.q, s.v...).Scan(&n, &n, &n, &detail); err != nil || !strings.Contains(detail, "COVERING INDEX") {
			t.Errorf("%v %s", err, detail)
		}
	}
}

// While another process holds the database, a work transaction waits without
// the store's only connection: everything else goes on.
func TestWorkWaitsForTheLockWithoutTheConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	s, err := New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	c, err := other.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.WorkTx(func(*WorkTx) error { return nil }) }()
	for began := time.Now(); time.Since(began) < 2*time.Second; time.Sleep(20 * time.Millisecond) {
		at := time.Now()
		if _, _, err := s.KVGet("g", "k"); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(at); d > time.Second {
			t.Fatalf("a read waited %v", d)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("it did not wait: %v", err)
	default:
	}
	if _, err := c.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var ms int
	if err := s.db.QueryRow(`PRAGMA busy_timeout`).Scan(&ms); err != nil || ms != 5000 {
		t.Fatalf("other statements wait %d ms for a lock now (%v)", ms, err)
	}
}
