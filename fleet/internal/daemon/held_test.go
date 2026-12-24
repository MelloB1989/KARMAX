package daemon

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// Holding changes with a session, a task and who gave it, a sibling slot's too, and with nothing else.
func TestHoldingChangesWithTheWork(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	was := f.Holding("agent-01")
	step := func(what string, want bool, do func()) {
		t.Helper()
		do()
		now := f.Holding("agent-01")
		if (now != was) != want {
			t.Errorf("%s: changed %v, want %v", what, now != was, want)
		}
		if f.Holding("agent-01:2") != now {
			t.Errorf("%s: its slots differ", what)
		}
		was = now
	}
	step("nothing", false, func() {})
	step("a task", true, func() { assignAs(t, f, "agent-01", "T1", "ram@example.com") })
	step("the same id, given by another", true, func() { assignAs(t, f, "agent-01", "T1", "operator") })
	step("a sibling's task", true, func() { assignAs(t, f, "agent-01:2", "T2", "operator") })
	step("a session", true, func() { set(f, "agent-01", func(s *reconcile.State) { s.SessionID = "s2" }) })
	step("its end", true, func() { set(f, "agent-01", func(s *reconcile.State) { s.Done = true }) })
	step("a phase", false, func() { set(f, "agent-01", func(s *reconcile.State) { s.Phase = reconcile.Working }) })
}

// A session's tasks are read from the ledger once, and again after an assignment.
func TestSessionTasksAreKept(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	set(f, "agent-03", func(s *reconcile.State) { s.SessionID = "s1" })
	is := func(session string, want ...string) {
		t.Helper()
		got, err := f.SessionTasks("agent-03", session)
		if slices.Sort(got); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v, want %v", session, got, err, want)
		}
	}
	is("s1")
	assignAs(t, f, "agent-03", "T1", "operator")
	is("s1", "T1")
	assignAs(t, f, "agent-03", "T2", "operator")
	is("s1", "T1", "T2")
	set(f, "agent-03", func(s *reconcile.State) { s.SessionID = "s2" })
	is("s2")
	is("s1", "T1", "T2")
	f.db.Close()
	is("s1", "T1", "T2")
	if _, err := f.SessionTasks("agent-03", "s3"); err == nil {
		t.Error("a ledger that cannot be read is no answer")
	}
}

// A task given while the ledger is read is not missing from what is kept.
func TestSessionTasksNeverMissAnAssignment(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	for _, session := range []string{"", "s1"} {
		set(f, "agent-03", func(s *reconcile.State) { s.SessionID = session })
		id := "T" + session
		f.heldRead = func() {
			f.heldRead = nil
			assignAs(t, f, "agent-03", id, "operator")
		}
		if _, err := f.SessionTasks("agent-03", session); err != nil {
			t.Fatal(err)
		}
		if got, err := f.SessionTasks("agent-03", session); err != nil || !slices.Contains(got, id) {
			t.Errorf("session %q: %v %v", session, got, err)
		}
	}
}

// What is kept is dropped only once the assignment is written: dropped sooner,
// it could be read again without it, and kept.
func TestSessionTasksAreDroppedOnceTheAssignmentIsWritten(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	set(f, "agent-03", func(s *reconcile.State) { s.SessionID = "s1" })
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec("BEGIN IMMEDIATE"); err != nil { // the ledger takes no writes, but is read
		t.Fatal(err)
	}
	seq := func() uint64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.held["agent-03"].seq
	}
	was := seq()
	done := make(chan error, 1)
	go func() { done <- f.Assign(context.Background(), "agent-03", "T1", "operator", "", t0) }()
	for f.State("agent-03").Task != "T1" {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if seq() != was {
		t.Error("dropped before it is written")
	}
	if _, err := raw.Exec("COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, err := f.SessionTasks("agent-03", "s1"); err != nil || !slices.Equal(got, []string{"T1"}) {
		t.Errorf("after: %v %v", got, err)
	}
}

// Tasks given before a session's id is known are that session's, before it is learned and after, and not the next one's.
func TestTasksOfASessionNotKnownYet(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	is := func(session string, want ...string) {
		t.Helper()
		got, err := f.SessionTasks("agent-03", session)
		if slices.Sort(got); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v, want %v", session, got, err, want)
		}
	}
	is("")
	assignAs(t, f, "agent-03", "T1", "operator")
	is("", "T1")
	assignAs(t, f, "agent-03", "T2", "lead-shop")
	is("", "T1", "T2")
	f.Tick(context.Background(), t0)
	if sid := f.State("agent-03").SessionID; sid != "s-agent-03" {
		t.Fatalf("session %q", sid)
	}
	is("s-agent-03", "T1", "T2")
	is("")
	assignAs(t, f, "agent-03", "T3", "operator")
	is("s-agent-03", "T1", "T2", "T3")

	f.event("agent-03", "fleet.rotate", "s-agent-03", map[string]string{"task": "T3"})
	set(f, "agent-03", func(s *reconcile.State) { s.SessionID = "" })
	is("")
	boxes["agent-03"].obs.Sessions[0].SessionID = "s2"
	f.Tick(context.Background(), t0)
	is("s2")
	is("s-agent-03", "T1", "T2", "T3")

	set(f, "agent-03", func(s *reconcile.State) { s.SessionID = "" }) // replaced before its id was known
	assignAs(t, f, "agent-03", "T4", "operator")
	is("", "T4")
	f.event("agent-03", "fleet.rotate", "", map[string]string{"task": "T4"})
	is("")
}

// A session whose tasks the ledger cannot file yet is not known yet.
func TestASessionIsKnownOnlyWithItsTasks(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	assignAs(t, f, "agent-03", "T1", "operator")
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER no BEFORE UPDATE ON events BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	f.Tick(context.Background(), t0)
	if sid := f.State("agent-03").SessionID; sid != "" {
		t.Errorf("session %q", sid)
	}
	if _, err := raw.Exec(`DROP TRIGGER no`); err != nil {
		t.Fatal(err)
	}
	f.Tick(context.Background(), t0)
	if got, err := f.SessionTasks("agent-03", f.State("agent-03").SessionID); err != nil || !slices.Equal(got, []string{"T1"}) || f.State("agent-03").SessionID == "" {
		t.Errorf("%v %v", got, err)
	}
}

// A locked ledger does not hold the tick up over a session's tasks: they are filed at a later one.
func TestALockedLedgerDoesNotHoldTheClaimUp(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	assignAs(t, f, "agent-03", "T1", "operator")
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	err = f.db.ClaimAssigned(context.Background(), "agent-03", "s1", claimWait)
	if took := time.Since(at); err == nil || took > 5*claimWait {
		t.Errorf("%v after %v", err, took)
	}
	at = time.Now()
	if err := f.db.ClaimAssigned(context.Background(), "agent-05", "s1", claimWait); err != nil || time.Since(at) > claimWait {
		t.Errorf("nothing to file: %v after %v", err, time.Since(at))
	}
	// Somebody else's write waits for the lock on the one connection.
	other := make(chan struct{})
	go func() { defer close(other); f.event("agent-03", "fleet.enable", "", nil) }()
	time.Sleep(50 * time.Millisecond)
	at = time.Now()
	err = f.db.ClaimAssigned(context.Background(), "agent-03", "s1", claimWait)
	if took := time.Since(at); err == nil || took > 5*claimWait {
		t.Errorf("behind another write: %v after %v", err, took)
	}
	if _, err := raw.Exec("COMMIT"); err != nil {
		t.Fatal(err)
	}
	<-other // it waited its own 5 s: the short wait was the claim's only
	if err := f.db.ClaimAssigned(context.Background(), "agent-03", "s1", claimWait); err != nil {
		t.Fatal(err)
	}
	if got, err := f.db.AssignedIn("agent-03", "s1"); err != nil || len(got) != 1 {
		t.Errorf("%v %v", got, err)
	}
	if evs := eventsOf(t, f, "fleet.enable"); len(evs) != 1 {
		t.Errorf("the other write was lost: %+v", evs)
	}
}
