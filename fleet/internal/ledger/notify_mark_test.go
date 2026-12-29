package ledger

import (
	"path/filepath"
	"testing"
)

// A ledger of before has no mark: its devices are read with none, and registering again gives one.
func TestAnOldLedgerGainsTheMark(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`ALTER TABLE notify_devices DROP COLUMN mark`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO notify_devices(id, login, token, platform, version, added, seen, stable_id, shared)
		VALUES('d1', 'ada@example.com', 'tok-1', 'ios', '1.0', 1, 1, 'n1', 0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l, err := db.NotifyDevices("ada@example.com")
	if err != nil || len(l) != 1 || l[0].Mark != "" || l[0].Token != "tok-1" {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := db.PutNotifyDevice(NotifyDevice{ID: "d2", Login: "ada@example.com", Token: "tok-1", Platform: "ios", StableID: "n1", Mark: "abc123"}, 10, t0); err != nil {
		t.Fatal(err)
	}
	if l, err = db.NotifyDevices("ada@example.com"); err != nil || len(l) != 1 || l[0].Mark != "abc123" || l[0].ID != "d1" {
		t.Fatalf("%+v %v", l, err)
	}
}
