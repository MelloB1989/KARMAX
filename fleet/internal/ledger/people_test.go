package ledger

import (
	"database/sql"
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

// A person is of no domain while each visit came from a shared device, and a ledger from before the column opens.
func TestPeopleSeenShared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO people_seen(login, seen, client, file, fetched) VALUES('old@example.org', 1, '', '', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`ALTER TABLE people_seen DROP COLUMN shared`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Unix(1790000000, 0).UTC()
	if err := db.SeePeople([]PersonSeen{
		{Login: "carol@example.org", Seen: at, Shared: true},
		{Login: "dana@example.org", Seen: at, Shared: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SeePeople([]PersonSeen{
		{Login: "carol@example.org", Seen: at.Add(time.Hour), Shared: true},
		{Login: "dana@example.org", Seen: at.Add(time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := db.PeopleSeen()
	want := []PersonSeen{{Login: "carol@example.org", Seen: at.Add(time.Hour), Shared: true}, {Login: "dana@example.org", Seen: at.Add(time.Hour)},
		{Login: "old@example.org", Seen: time.Unix(0, 1).UTC(), Shared: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %v", got, err)
	}
}

// SeePeople writes all or none.
func TestSeePeopleIsOneTransaction(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.sql.Exec(`CREATE TRIGGER full BEFORE INSERT ON people_seen WHEN NEW.login = 'bob@example.org' BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1790000000, 0).UTC()
	if err := db.SeePeople([]PersonSeen{{Login: "ada@example.com", Seen: at}, {Login: "bob@example.org", Seen: at}}); err == nil {
		t.Fatal("no error")
	}
	if got, err := db.PeopleSeen(); err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

// A ledger made by either side of release-25 alone opens with both columns: people_seen.shared and notify_devices.mark.
func TestALedgerOfEitherSideGetsBothColumns(t *testing.T) {
	for name, drop := range map[string]string{
		"without people_seen.shared":  `ALTER TABLE people_seen DROP COLUMN shared`,
		"without notify_devices.mark": `ALTER TABLE notify_devices DROP COLUMN mark`,
		"without either":              `ALTER TABLE people_seen DROP COLUMN shared; ALTER TABLE notify_devices DROP COLUMN mark`,
	} {
		path := filepath.Join(t.TempDir(), "fleet.db")
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.Exec(drop); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if db, err = Open(path); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, c := range [][2]string{{"people_seen", "shared"}, {"notify_devices", "mark"}} {
			var n int
			if err := db.sql.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, c[0], c[1]).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s: %s.%s is not there: %v", name, c[0], c[1], err)
			}
		}
		db.Close()
	}
}

// A row an older fleetd wrote, in the old five-column table or into the new one, is shared:
// it stays of no domain after a shared visit, and only a visit from the own tailnet makes it of one.
func TestAnOlderFleetdsRowIsShared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE people_seen (
  login TEXT PRIMARY KEY, seen INTEGER NOT NULL, client TEXT NOT NULL, file TEXT NOT NULL, fetched INTEGER NOT NULL);
INSERT INTO people_seen(login, seen, client, file, fetched) VALUES('before@example.org', 1, '', '', 0)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// What an older fleetd writes after a way back, with the column there.
	if _, err := db.sql.Exec(`INSERT INTO people_seen(login, seen, client, file, fetched) VALUES('between@example.org', 1, '', '', 0)`); err != nil {
		t.Fatal(err)
	}
	logins := []string{"before@example.org", "between@example.org"}
	shared := func(why string, want bool) {
		t.Helper()
		ps, err := db.PeopleSeen()
		if err != nil || len(ps) != len(logins) {
			t.Fatalf("%s: %+v %v", why, ps, err)
		}
		for _, p := range ps {
			if p.Shared != want {
				t.Errorf("%s: %s shared %v, want %v", why, p.Login, p.Shared, want)
			}
		}
	}
	shared("as it was written", true)
	at := time.Unix(1790000000, 0).UTC()
	for _, own := range []bool{false, true} {
		var ps []PersonSeen
		for _, l := range logins {
			ps = append(ps, PersonSeen{Login: l, Seen: at, Shared: !own})
		}
		if err := db.SeePeople(ps); err != nil {
			t.Fatal(err)
		}
		if own {
			shared("after a visit from the own tailnet", false)
		} else {
			shared("after a shared visit", true)
		}
	}
}

// Only a person's last card is kept, under their login in lower case.
func TestSetupCards(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Unix(1790000000, 0).UTC()
	for _, c := range []SetupCard{
		{Login: "Ada@Example.com", Card: "github", Reason: "wrong_account", At: at},
		{Login: "bob@example.org", Card: "tools", Reason: "missing", At: at},
		{Login: "ada@example.com", Card: "done", At: at.Add(time.Hour)},
	} {
		if err := db.SetSetupCard(c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.SetupCards()
	want := []SetupCard{{Login: "ada@example.com", Card: "done", At: at.Add(time.Hour)}, {Login: "bob@example.org", Card: "tools", Reason: "missing", At: at}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %v", got, err)
	}
}
