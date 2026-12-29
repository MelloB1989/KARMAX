package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

// A ledger of an older fleetd: its questions that had a later word are not all passed on at the first start.
func TestOldOvertakenQuestionsAreNotPassedOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1000, 0)
	for _, r := range []Relay{{Task: "old", Kind: KindQuestion}, {Task: "old", Kind: KindProgress}, {Task: "open", Kind: KindQuestion}} {
		if r.Kind == KindQuestion {
			if err := db.OpenTask(r.Task, "agent-01", "cc-1", at); err != nil {
				t.Fatal(err)
			}
		}
		r.From, r.To, r.Text, r.At, r.Delivered = "agent-01", "cc-1", "x", at, true
		if err := db.AddRelay(r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.sql.Exec(`ALTER TABLE relays DROP COLUMN retold`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if qs, err := db.ToPassOn(); err != nil || len(qs) != 1 || qs[0].Task != "open" {
		t.Fatalf("%+v %v", qs, err)
	}
}
