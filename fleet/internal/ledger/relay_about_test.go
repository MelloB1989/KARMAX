package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

// An older fleetd held an escalation with nothing that tied it to its
// question. Opened by this one, it is tied to it, and goes on only while the
// question is; what else was held under no task stays pending.
func TestALedgerOfAnOlderFleetdOpensAndItsHeldEscalationsEnd(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"about", "why"} {
		if _, err := db.sql.Exec(`ALTER TABLE relays DROP COLUMN ` + c); err != nil {
			t.Fatal(err)
		}
	}
	add := func(from, to, task, kind, text, state string) {
		t.Helper()
		if _, err := db.sql.Exec(`INSERT INTO relays(sender, recipient, at, delivered, text, error, task, kind) VALUES(?,?,?,?,?,?,?,?)`,
			from, to, t0.Unix(), state == "", text, nullStr(state), nullStr(task), kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, task := range []string{"T1", "T10", "T2"} {
		_ = db.OpenTask(task, "agent-01", "operator", t0)
		add("agent-01", "operator", task, KindQuestion, "which?", "")
	}
	add("agent-01", "karmax", "", KindReport, "Task T1: agent-01 asked operator a question 10m ago and nobody has answered.", Held)
	add("agent-01", "karmax", "", KindReport, "Task T10: agent-01 asked operator a question 10m ago and nobody has answered.", Held)
	add("agent-01", "karmax", "", KindReport, "Task T2: agent-01 asked operator a question 10m ago and nobody has answered.", Sending)
	add("fleetd", "karmax", "", KindReport, "disk full", Held)
	add("operator", "agent-01", "T1", KindAnswer, "this one", "")
	_ = db.CloseTask("T2", t0.Add(time.Hour), "done", "", "")
	db.Close()

	for range 2 { // and again: the columns are there
		if db, err = Open(path); err != nil {
			t.Fatal(err)
		}
		if _, err := db.InterruptRelays(); err != nil {
			t.Fatal(err)
		}
		got, err := db.Pending("karmax", time.Time{})
		if err != nil || len(got) != 2 || got[0].Text[:9] != "Task T10:" || got[1].Text != "disk full" {
			t.Fatalf("pending = %+v, %v; want T10's escalation and the disk", got, err)
		}
		db.Close()
	}
}
