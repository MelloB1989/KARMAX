package ledger

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// A ledger from before the table opens, and a visit without a client or a file leaves the ones before.
func TestPeopleSeen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`DROP TABLE people_seen`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Unix(1790000000, 0).UTC()
	for _, p := range []PersonSeen{
		{Login: "Ada@Example.com", Seen: at, Client: "tool/1.0", File: "tool/install.sh", Fetched: at},
		{Login: "ada@example.com", Seen: at.Add(time.Hour)},
		{Login: "bob@example.org", Seen: at},
	} {
		if err := db.SeePerson(p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.PeopleSeen()
	want := []PersonSeen{{Login: "ada@example.com", Seen: at.Add(time.Hour), Client: "tool/1.0", File: "tool/install.sh", Fetched: at}, {Login: "bob@example.org", Seen: at}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %v", got, err)
	}
}
