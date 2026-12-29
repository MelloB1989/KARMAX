package ledger

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func spansOf(t *testing.T, db *DB, project string) (out []string) {
	t.Helper()
	l, err := db.ProjectSpans(project)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range l {
		e := "-"
		if !s.Ended.IsZero() {
			e = s.Ended.UTC().Format("15:04")
		}
		out = append(out, s.Kind+" "+s.Ref+" "+s.Began.UTC().Format("15:04")+" "+e)
	}
	return out
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("got %q, want %q", got[i], want[i])
		}
	}
}

func TestWorkSpansKeepEveryRunOfATaskAndAJob(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return day.Add(time.Duration(m) * time.Minute) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.OpenTask("T1", "a", "lead-p", at(0)))
	must(db.SetTaskPlan("T1", "p", "", ""))
	must(db.CloseTask("T1", at(5), "undelivered", "", ""))
	must(db.OpenTask("T1", "b", "lead-p", at(7)))
	must(db.OpenTask("T2", "b", "other", at(8))) // of no project
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.sql.Exec(q, args...)
		must(err)
	}
	exec(`INSERT INTO jobs(id, task, agent, kind, cmd, cpu, mem_gb, disk_gb, timeout, state, queued) VALUES('j1','T1','b','build','x',1,1,1,1,'queued',?)`, at(10).Unix())
	exec(`UPDATE jobs SET state='starting', started=? WHERE id='j1'`, at(12).Unix())
	exec(`UPDATE jobs SET state='running' WHERE id='j1'`)
	exec(`UPDATE jobs SET state='queued', started=NULL, queued=? WHERE id='j1'`, at(14).Unix()) // its host went away
	exec(`UPDATE jobs SET state='starting', started=? WHERE id='j1'`, at(15).Unix())
	exec(`UPDATE jobs SET state='done', ended=? WHERE id='j1'`, at(20).Unix())
	want := []string{"task T1 00:00 00:05", "task T1 00:07 -", "queued j1 00:10 00:12", "running j1 00:12 00:14", "queued j1 00:14 00:15", "running j1 00:15 00:20"}
	same(t, spansOf(t, db, "p"), want...)
	since, err := db.RecordedSince()
	must(err)
	db.Close()
	db, err = Open(path) // a restart fills nothing in twice
	must(err)
	defer db.Close()
	same(t, spansOf(t, db, "p"), want...)
	if again, err := db.RecordedSince(); err != nil || !again.Equal(since) {
		t.Errorf("recorded since %v, then %v (%v)", since, again, err)
	}
}

func TestWorkSpansOfAnOlderLedgerAreFilledFromItsRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{ // as an older fleetd left it
		`DROP TRIGGER span_task_new`, `DELETE FROM work_spans`, `DELETE FROM time_recorded`,
		`INSERT INTO tasks(id, agent, assigned, closed, project) VALUES('T1','a',60,300,'p'), ('T2','a',360,NULL,'p')`,
	} {
		if _, err := db.sql.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	same(t, spansOf(t, db, "p"), "task T1 00:01 00:05", "task T2 00:06 -")
}

// Without the index each task of a project's time reads every message there is.
func TestATasksMessagesAreFoundByAnIndex(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var a, b, c int
	var plan string
	if err := db.sql.QueryRow(`EXPLAIN QUERY PLAN SELECT id FROM relays WHERE task='T1' AND id > 0 ORDER BY id`).Scan(&a, &b, &c, &plan); err != nil || !strings.Contains(plan, "relays_task") {
		t.Errorf("%q %v", plan, err)
	}
}

// A ledger of before spans had an agent: those still open get theirs, and every new one.
func TestATasksSpansKeepTheirAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	do := func(qs ...string) {
		t.Helper()
		for _, q := range qs {
			if _, err := db.sql.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	do(`DROP TRIGGER span_task_agent`, `ALTER TABLE work_spans DROP COLUMN agent`,
		`INSERT INTO tasks(id, agent, assigned) VALUES('T1','a',60), ('T2','a',70)`, `UPDATE tasks SET closed=90 WHERE id='T2'`)
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.OpenTask("T1", "b", "operator", time.Unix(100, 0)); err != nil { // moved
		t.Fatal(err)
	}
	for agent, want := range map[string]string{"a": "T1 60-100", "b": "T1 100-"} {
		m, err := db.AgentSpans(t.Context(), agent, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for id, l := range m {
			for _, s := range l {
				end := ""
				if !s.Ended.IsZero() {
					end = fmt.Sprint(s.Ended.Unix())
				}
				got = append(got, fmt.Sprintf("%s %d-%s", id, s.Began.Unix(), end))
			}
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %q, want %q", agent, got, want)
		}
	}
}
