package ledger

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// A ledger of a fleetd from before the tokens gets their tables, and keeps what it has.
func TestAnOldLedgerGetsTheClaudeTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	now := time.Now().UTC()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutSecret("openai", []byte("sealed"), now); err != nil {
		t.Fatal(err)
	}
	db.Close()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE claude_tokens; DROP TABLE claude_token_uses`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for range 2 {
		if db, err = Open(path); err != nil {
			t.Fatal(err)
		}
		if ts, err := db.ClaudeTokens(); err != nil || len(ts) != 0 {
			t.Fatalf("%v %v", ts, err)
		}
		if b, err := db.SealedSecret("openai"); err != nil || string(b) != "sealed" {
			t.Fatalf("%q %v", b, err)
		}
		db.Close()
	}
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	want := ClaudeToken{Login: "asha@example.com", Account: "a@example.com", Org: "org-1", PoolTold: true, Saved: now, Good: now, Expires: now.Add(time.Hour), Checked: now}
	if err := db.PutClaudeToken(want, []byte("box")); err != nil {
		t.Fatal(err)
	}
	got, sealed, err := db.ClaudeToken(" Asha@example.com")
	if err != nil || got != want || string(sealed) != "box" {
		t.Errorf("%+v %q %v", got, sealed, err)
	}
}
