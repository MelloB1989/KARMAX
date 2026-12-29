package daemon

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// handRestored: ram@example.com's R1 is open and idle on agent-05; the operator restores the lead's parked session there by
// hand (fleetctl restore), which goes on and opens a skill. Everything goes through the daemon's own calls.
func handRestored(t *testing.T) *Fleet {
	t.Helper()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	ok(t, f.Assign(t.Context(), "agent-03", "shop-1", "lead-shop", "", minute(0)))
	ok(t, f.Assign(t.Context(), "agent-05", "R1", "ram@example.com", "", minute(1)))
	boxes["agent-03"].transcript["s-agent-03"] = opens("c1", "worktrunk", minute(2))
	m, err := f.archiveSession(t.Context(), "agent-03", f.box("agent-03"), f.State("agent-03"), "s-agent-03", "shop-1", "parked", minute(5))
	ok(t, err)
	ok(t, f.db.CloseTask("shop-1", minute(5), "parked", "", ""))
	ok(t, f.Restore(t.Context(), m.ID, "agent-05", minute(10)))
	r1, err := f.db.Task("R1")
	ok(t, err)
	t.Logf("after the restore: state task %q, session %q, R1 closed %v", f.State("agent-05").Task, f.State("agent-05").SessionID, !r1.Closed.IsZero())
	boxes["agent-05"].transcript["s-agent-03"] = opens("c1", "worktrunk", minute(2)) + opens("c2", "acme-merger", minute(12))
	return f
}

func TestProbe3AHandRestoredSessionsReportShowsNothingAtTheOldTask(t *testing.T) {
	t.Parallel()
	f := handRestored(t)
	ok(t, f.Tell(t.Context(), "agent-05", "lead-shop", "shop goes on", minute(15)))
	if s := skillsNow(t, f, "R1"); s != nil && strings.Contains(opened(s), "acme-merger") {
		t.Errorf("ram@example.com's R1 shows what the restored lead-shop session opened: %s", opened(s))
	}
}

func TestProbe3AHandRestoredSessionsArchiveShowsNothingAtTheOldTask(t *testing.T) {
	t.Parallel()
	f := handRestored(t)
	ok(t, f.Assign(t.Context(), "agent-05", "O2", "operator", "", minute(20))) // supersedes R1
	_, err := f.archiveSession(t.Context(), "agent-05", f.box("agent-05"), f.State("agent-05"), "s-agent-03", "O2", "done", minute(30))
	ok(t, err)
	if s := skillsNow(t, f, "R1"); s != nil && strings.Contains(opened(s), "acme-merger") {
		t.Errorf("ram@example.com's R1 shows what the restored lead-shop session opened: %s", opened(s))
	}
}

// Control: without the restore R1's own use is R1's.
func TestProbe3ControlATasksOwnUseIsShown(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	ok(t, f.Assign(t.Context(), "agent-05", "R1", "ram@example.com", "", minute(1)))
	boxes["agent-05"].transcript["s-agent-05"] = opens("c1", "worktrunk", minute(2))
	ok(t, f.Tell(t.Context(), "agent-05", "ram@example.com", "done", minute(3)))
	if s := skillsNow(t, f, "R1"); s == nil || opened(s) != "worktrunk 1" {
		t.Errorf("%+v", s)
	}
}

// probe2's restored session, but put on agent-05 by the daemon's own restore, as resumeSession does.
func TestProbe3ARestoredSessionAsTheDaemonRestoresIt(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	ok(t, f.Assign(t.Context(), "agent-03", "shop-1", "lead-shop", "", minute(0)))
	ok(t, f.Assign(t.Context(), "agent-05", "X", "ram@example.com", "", minute(0)))
	boxes["agent-03"].transcript["s-agent-03"] = opens("c1", "acme-merger", minute(5))
	m, err := f.archiveSession(t.Context(), "agent-03", f.box("agent-03"), f.State("agent-03"), "s-agent-03", "shop-1", "parked", minute(8))
	ok(t, err)
	ok(t, f.db.CloseTask("shop-1", minute(8), "parked", "", ""))
	ok(t, f.db.CloseTask("X", minute(9), "done", "", ""))
	ok(t, f.assign("agent-05", "shop-1b", "lead-shop", minute(20)))
	ok(t, f.db.SetTaskSkills("shop-1b", []string{"acme-merger"}))
	ok(t, f.restore(t.Context(), m.ID, "agent-05", "shop-1b", minute(20)))
	boxes["agent-05"].transcript["s-agent-03"] = opens("c1", "acme-merger", minute(5)) + opens("c2", "worktrunk", minute(21))
	ok(t, f.Tell(t.Context(), "agent-05", "lead-shop", "shop is done", minute(25)))
	if got := lastReport(t, f, "shop-1b"); strings.Contains(got, "not opened") {
		t.Errorf("%q", got)
	}
	_, err = f.archiveSession(t.Context(), "agent-05", f.box("agent-05"), f.State("agent-05"), "s-agent-03", "shop-1b", "done", minute(30))
	ok(t, err)
	if s := skillsNow(t, f, "X"); s != nil && len(s.Opened) > 0 {
		t.Errorf("X: %s", opened(s))
	}
	if s := skillsNow(t, f, "shop-1b"); opened(s) != "worktrunk 1" {
		t.Errorf("shop-1b: %s", opened(s))
	}
}

// The operator's T1 is mid-turn when a full-scope caller gives the agent ram@example.com's T2: the turn goes on with T1's work.
func TestProbe3AssignedMidTurnShowsNoOldWork(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	st := f.State("agent-03")
	st.Phase, st.TurnOpen = reconcile.Working, true
	f.setState(st)
	ok(t, f.Assign(t.Context(), "agent-03", "T2", "ram@example.com", "", minute(5)))
	b.transcript["s-agent-03"] = opens("c1", "acme-merger", minute(6)) // still T1's turn
	ok(t, f.Tell(t.Context(), "agent-03", "ram@example.com", "T2 is done", minute(9)))
	if s := skillsNow(t, f, "T2"); s != nil && strings.Contains(opened(s), "acme-merger") {
		t.Errorf("T2 shows what T1's turn opened: %s", opened(s))
	}
}
