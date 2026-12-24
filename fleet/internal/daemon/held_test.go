package daemon

import (
	"slices"
	"testing"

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
