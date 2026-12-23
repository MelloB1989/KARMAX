package store

import (
	"path/filepath"
	"strings"
	"testing"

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
