package daemon

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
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

// Read while the assignments go on, a session's tasks are never kept without one that was given by then.
func TestSessionTasksNeverMissAnAssignment(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	set(f, "agent-03", func(s *reconcile.State) { s.SessionID = "s1" })
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = f.SessionTasks("agent-03", "s1")
				}
			}
		}()
	}
	defer wg.Wait()
	defer close(stop)
	for i := range 150 {
		id := "T" + strconv.Itoa(i)
		assignAs(t, f, "agent-03", id, "operator")
		time.Sleep(time.Millisecond) // a read that began before it is kept by now, if it ever is
		if got, err := f.SessionTasks("agent-03", "s1"); err != nil || !slices.Contains(got, id) {
			t.Fatalf("%s is missing: %d tasks, %v", id, len(got), err)
		}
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
