package ledger

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// A ledger whose grants predate projects keeps them, moved to the table
// that has a project, and opening it again moves nothing twice.
func TestOpenMovesAnOldLedgersGrantsToTheProjectTable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE secrets (name TEXT PRIMARY KEY, sealed BLOB NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL,
			read_at INTEGER, read_agent TEXT, read_task TEXT)`,
		`CREATE TABLE secret_grants (secret TEXT NOT NULL, task TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '',
			granted INTEGER NOT NULL, expires INTEGER, by TEXT, PRIMARY KEY (secret, task, agent))`,
		`INSERT INTO secrets VALUES('openai', x'00', 1, 1, NULL, NULL, NULL)`,
		`INSERT INTO secret_grants VALUES('openai', 'T1', '', 1, NULL, 'operator'), ('openai', '', 'agent-03', 1, NULL, NULL)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	for range 2 {
		db, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		ok, err := db.Granted("openai", "agent-09", "T1", "", t0)
		if err != nil || !ok {
			t.Fatalf("the task's grant: %v %v", ok, err)
		}
		ss, _ := db.Secrets(t0)
		if len(ss) != 1 || len(ss[0].Grants) != 2 {
			t.Fatalf("secrets = %+v", ss)
		}
		db.Close()
	}
}

func TestAGrantIsToATaskAnAgentOrAProjectEachItsOwn(t *testing.T) {
	db := open(t)
	if err := db.PutSecret("openai", []byte{0}, t0); err != nil {
		t.Fatal(err)
	}
	for _, g := range []Grant{
		{Secret: "openai", Project: "karmax", Granted: t0},
		{Secret: "openai", Project: "karmax", Granted: t0, Expires: t0.Add(time.Hour)}, // replaces the one before
		{Secret: "openai", Project: "other", Granted: t0},
		{Secret: "openai", Task: "T1", Granted: t0},
	} {
		if err := db.AddGrant(g); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		agent, task, project string
		at                   time.Time
		want                 bool
	}{
		{"agent-03", "T9", "karmax", t0, true},
		{"agent-03", "T9", "other", t0, true},
		{"agent-03", "T1", "", t0, true},
		{"agent-03", "T9", "", t0, false},
		{"agent-03", "T9", "third", t0, false},
		{"agent-03", "T9", "karmax", t0.Add(time.Hour), false}, // its ttl passed
	}
	for _, c := range cases {
		if ok, err := db.Granted("openai", c.agent, c.task, c.project, c.at); err != nil || ok != c.want {
			t.Errorf("%+v: %v %v", c, ok, err)
		}
	}
	if ok, _ := db.Revoke("openai", "", "", "other"); !ok {
		t.Fatal("revoke the project grant")
	}
	if ok, _ := db.Revoke("openai", "", "", "other"); ok {
		t.Fatal("revoked twice")
	}
}

func TestReleasesAreLoggedAndRead(t *testing.T) {
	db := open(t)
	for i, r := range []Release{
		{Secret: "openai", Agent: "agent-03", Task: "T1", Via: "exec"},
		{Secret: "npm", Agent: "agent-03", Task: "T1", Project: "karmax", Job: "job-1", Via: "job"},
		{Secret: "openai", Agent: "agent-05", Task: "T2", Via: "exec"},
	} {
		r.At = t0.Add(time.Duration(i) * time.Minute)
		if err := db.AddRelease(r); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := db.ReadBefore("openai", "agent-05"); !ok {
		t.Fatal("agent-05 read openai")
	}
	if ok, _ := db.ReadBefore("npm", "agent-05"); ok {
		t.Fatal("agent-05 never read npm")
	}
	if n, _ := db.ReleasesSince(t0.Add(time.Minute)); n != 2 {
		t.Fatalf("since = %d", n)
	}
	rs, err := db.Releases("npm", time.Time{})
	if err != nil || len(rs) != 1 || rs[0].Job != "job-1" || rs[0].Project != "karmax" || rs[0].Via != "job" || !rs[0].At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("releases = %+v, %v", rs, err)
	}
}
