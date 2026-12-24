package ledger

import (
	"database/sql"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func oldLedger(t *testing.T, qs ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, q := range append([]string{
		`CREATE TABLE secrets (name TEXT PRIMARY KEY, sealed BLOB NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL,
			read_at INTEGER, read_agent TEXT, read_task TEXT)`,
		`CREATE TABLE secret_grants (secret TEXT NOT NULL, task TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '',
			granted INTEGER NOT NULL, expires INTEGER, by TEXT, PRIMARY KEY (secret, task, agent))`,
		`CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, agent TEXT NOT NULL, at INTEGER NOT NULL,
			kind TEXT NOT NULL, session TEXT, detail TEXT)`,
	}, qs...) {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// A ledger whose grants predate projects keeps them, moved once to the
// table that has a project: a grant revoked after is not brought back by
// opening it again, and the old table is emptied, so an older fleetd run
// on the ledger does not bring it back either.
func TestOpenMovesAnOldLedgersGrantsOnceAndKeepsThem(t *testing.T) {
	t.Parallel()
	p := oldLedger(t,
		`INSERT INTO secrets VALUES('openai', x'00', 1, 1, NULL, NULL, NULL)`,
		`INSERT INTO secret_grants VALUES('openai', 'T1', '', 1, NULL, 'operator'), ('openai', '', 'agent-03', 1, NULL, NULL)`)
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.Granted("openai", "agent-09", "T1", "", t0); err != nil || !ok {
		t.Fatalf("the task's grant: %v %v", ok, err)
	}
	if ss, _ := db.Secrets(t0); len(ss) != 1 || len(ss[0].Grants) != 2 {
		t.Fatalf("secrets = %+v", ss)
	}
	if ok, err := db.Revoke("openai", "T1", "", ""); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	db.Close()
	for range 2 {
		db, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if ss, _ := db.Secrets(t0); len(ss[0].Grants) != 1 || ss[0].Grants[0].Agent != "agent-03" {
			t.Fatalf("after reopening: %+v", ss[0].Grants)
		}
		var n int
		if err := db.sql.QueryRow(`SELECT count(*) FROM secret_grants`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("the old table: %d rows, %v", n, err)
		}
		db.Close()
	}
}

// An older fleetd's reads, in its event log, seed the release log and the
// readers: none of them is a first read, and those known only from the log
// wait to be alerted.
func TestOpenSeedsTheReleaseLogFromTheReadEvents(t *testing.T) {
	t.Parallel()
	p := oldLedger(t,
		`INSERT INTO secrets VALUES('openai', x'00', 1, 1, 300, 'agent-07', 'T7')`,
		`INSERT INTO events(agent, at, kind, detail) VALUES
			('agent-03', 100, 'fleet.secret.read', '{"secret":"openai","task":"T1"}'),
			('agent-03', 200, 'fleet.secret.read', '{"secret":"openai","task":"T2"}'),
			('agent-05', 250, 'fleet.secret.denied', '{"secret":"openai"}'),
			('agent-05', 260, 'fleet.secret.read', 'not json')`)
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rs, _ := db.Releases("", time.Time{})
	if len(rs) != 2 || rs[0].Via != "log" || rs[0].Agent != "agent-03" || rs[0].Task != "T1" || rs[1].Task != "T2" {
		t.Fatalf("seeded = %+v", rs)
	}
	// agent-03 is only in the events, which hooks could write: not trusted.
	// agent-07 is the secret's last reader, fleetd's own record.
	if nr, _ := db.NewReaders(); len(nr) != 1 || nr[0].Agent != "agent-03" || nr[0].Via != "log" {
		t.Fatalf("new readers = %+v", nr)
	}
	first, _ := db.AddReleases([]Release{
		{At: t0, Secret: "openai", Agent: "agent-03", Via: "exec"},
		{At: t0, Secret: "openai", Agent: "agent-07", Via: "exec"},
		{At: t0, Secret: "openai", Agent: "agent-05", Via: "exec"},
	})
	if !slices.Equal(first, []bool{false, false, true}) {
		t.Fatalf("first = %v", first)
	}
	if c, _ := db.SecretAlertState("cursor"); c != rs[1].ID {
		t.Fatalf("cursor = %d: the seeded log is not walked for alerts", c)
	}
}

// With secrets but no read log, nothing waits: the last reader is known,
// and any other agent's first read is new from the start.
func TestOpenWithNoReadLogKnowsTheLastReaderOnly(t *testing.T) {
	t.Parallel()
	db, err := Open(oldLedger(t, `INSERT INTO secrets VALUES('openai', x'00', 1, 1, 5, 'agent-03', 'T1')`))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := db.SecretAlertState("first_read_grace"); g != 0 {
		t.Fatalf("grace = %d", g)
	}
	first, err := db.AddReleases([]Release{
		{At: t0, Secret: "openai", Agent: "agent-03", Via: "exec"},
		{At: t0, Secret: "openai", Agent: "agent-05", Via: "exec"},
	})
	if err != nil || !slices.Equal(first, []bool{false, true}) {
		t.Fatalf("first = %v, %v", first, err)
	}
	if nr, _ := db.NewReaders(); len(nr) != 1 || nr[0].Agent != "agent-05" {
		t.Fatalf("new readers = %+v", nr)
	}
}

// Removing a secret forgets its readers, so the same name put again has
// its first reads alerted; its releases stay in the log.
func TestRemoveSecretForgetsItsReaders(t *testing.T) {
	t.Parallel()
	db := open(t)
	for _, n := range []string{"openai", "npm"} {
		if err := db.PutSecret(n, []byte{0}, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddReleases([]Release{{At: t0, Secret: n, Agent: "agent-03", Via: "exec"}}); err != nil {
			t.Fatal(err)
		}
	}
	nr, _ := db.NewReaders()
	if err := db.ReadersAlerted(nr); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.RemoveSecret("openai"); !ok || err != nil {
		t.Fatalf("remove = %v, %v", ok, err)
	}
	if err := db.PutSecret("openai", []byte{1}, t0); err != nil {
		t.Fatal(err)
	}
	first, err := db.AddReleases([]Release{
		{At: t0, Secret: "openai", Agent: "agent-03", Via: "exec"},
		{At: t0, Secret: "npm", Agent: "agent-03", Via: "exec"},
	})
	if err != nil || !slices.Equal(first, []bool{true, false}) {
		t.Fatalf("first = %v, %v", first, err)
	}
	if rs, _ := db.Releases("openai", time.Time{}); len(rs) != 2 {
		t.Fatalf("releases = %+v", rs)
	}
	if ok, _ := db.RemoveSecret("openai"); !ok {
		t.Fatal("remove again")
	}
	if ok, err := db.RemoveSecret("openai"); ok || err != nil {
		t.Fatalf("remove twice = %v, %v", ok, err)
	}
	// The read after the put was never alerted: rm keeps it until it is.
	nr, _ = db.NewReaders()
	if len(nr) != 1 || nr[0].Secret != "openai" || nr[0].Agent != "agent-03" {
		t.Fatalf("pending after rm = %+v", nr)
	}
	if err := db.ReadersAlerted(nr); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.sql.QueryRow(`SELECT count(*) FROM secret_readers WHERE secret='openai'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a removed secret's readers once alerted: %d, %v", n, err)
	}
}

func TestAGrantIsToATaskAnAgentOrAProjectEachItsOwn(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	db := open(t)
	var rs []Release
	for i, r := range []Release{
		{Secret: "openai", Agent: "agent-03", Task: "T1", Via: "exec"},
		{Secret: "npm", Agent: "agent-03", Task: "T1", Project: "karmax", Job: "job-1", Via: "job"},
		{Secret: "openai", Agent: "agent-05", Task: "T2", Via: "exec"},
		{Secret: "openai", Agent: "agent-03", Task: "T1", Via: "exec"},
	} {
		r.At = t0.Add(time.Duration(i) * time.Minute)
		rs = append(rs, r)
	}
	first, err := db.AddReleases(rs)
	if err != nil || !slices.Equal(first, []bool{true, true, true, false}) {
		t.Fatalf("first = %v, %v", first, err)
	}
	got, err := db.Releases("npm", time.Time{})
	if err != nil || len(got) != 1 || got[0].Job != "job-1" || got[0].Project != "karmax" || got[0].Via != "job" || !got[0].At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("releases = %+v, %v", got, err)
	}
	if got, _ := db.ReleasesAfter(got[0].ID, 1); len(got) != 1 || got[0].Agent != "agent-05" {
		t.Fatalf("after = %+v", got)
	}
	nr, _ := db.NewReaders()
	if len(nr) != 3 || nr[0].Secret != "openai" || nr[0].Agent != "agent-03" || nr[0].Task != "T1" {
		t.Fatalf("new readers = %+v", nr)
	}
	if err := db.ReadersAlerted(nr[:2]); err != nil {
		t.Fatal(err)
	}
	if nr, _ := db.NewReaders(); len(nr) != 1 || nr[0].Agent != "agent-05" {
		t.Fatalf("after alerting two = %+v", nr)
	}
}

// Of reads at once by one agent of one secret, exactly one is its first.
func TestConcurrentReadsHaveOneFirst(t *testing.T) {
	t.Parallel()
	db := open(t)
	var wg sync.WaitGroup
	var firsts atomic.Int32
	for range 20 {
		wg.Go(func() {
			first, err := db.AddReleases([]Release{{At: t0, Secret: "openai", Agent: "agent-03", Via: "exec"}})
			if err != nil {
				t.Error(err)
			}
			if len(first) == 1 && first[0] {
				firsts.Add(1)
			}
		})
	}
	wg.Wait()
	if n := firsts.Load(); n != 1 {
		t.Fatalf("%d firsts", n)
	}
}

// A task's project is the projects core's tasks.project; a ledger without
// that column has none.
func TestTaskProjectIsTheTasksProjectColumn(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := db.OpenTask("T1", "agent-03", "operator", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`ALTER TABLE tasks DROP COLUMN project`); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.TaskProject("T1"); ok || db.HasTaskProjects() {
		t.Fatalf("project with no column = %q", p)
	}
	if _, err := db.sql.Exec(`ALTER TABLE tasks ADD COLUMN project TEXT`); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.TaskProject("T1"); ok {
		t.Fatalf("project unset = %q", p)
	}
	if _, err := db.sql.Exec(`UPDATE tasks SET project='karmax' WHERE id='T1'`); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.TaskProject("T1"); !ok || p != "karmax" {
		t.Fatalf("project = %q, %v", p, ok)
	}
	if p, ok := db.TaskProject("T9"); ok {
		t.Fatalf("an unknown task's project = %q", p)
	}
}

// A ledger migrated before the old table was emptied, then run by an older
// fleetd that wrote it again, has it emptied at the next open; the grants
// that count stay.
func TestOpenEmptiesTheOldGrantsTableOfAMigratedLedger(t *testing.T) {
	t.Parallel()
	p := oldLedger(t, `INSERT INTO secrets VALUES('openai', x'00', 1, 1, NULL, NULL, NULL)`,
		`INSERT INTO secret_grants VALUES('openai', '', 'agent-03', 1, NULL, NULL)`)
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.Revoke("openai", "", "agent-03", ""); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if _, err := db.sql.Exec(`INSERT INTO secret_grants VALUES('openai', '', 'agent-03', 1, NULL, NULL)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(p); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.sql.QueryRow(`SELECT count(*) FROM secret_grants`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the old table: %d rows, %v", n, err)
	}
	if ok, err := db.Granted("openai", "agent-03", "T1", "", t0); err != nil || ok {
		t.Fatalf("a revoked grant came back: %v %v", ok, err)
	}
}

// No project and a ledger that does not answer are told apart.
func TestTaskFiledSaysWhenItCannotBeRead(t *testing.T) {
	t.Parallel()
	db := open(t)
	if p, err := db.TaskFiled("T-none"); p != "" || err != nil {
		t.Fatalf("no such task: %q %v", p, err)
	}
	db.Close()
	if _, err := db.TaskFiled("T-none"); err == nil {
		t.Error("a closed ledger answered")
	}
}
