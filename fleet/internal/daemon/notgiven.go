package daemon

import (
	"regexp"
	"slices"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// notThrough is the note fleetd leaves on a plan task whose hand-out did not get to an agent (planTaskClosed, noteUndelivered).
var notThrough = regexp.MustCompile(`^(the brief of )?task \S+ did not get through`)

// couldNotGive says that a plan task is ready because its last hand-out failed, and nobody ran it by hand since: its
// count says so, or its newest run ended that way, or its note does. The last two are all there is of a hand-out from
// before fleetd counted them. ts is the project's tasks, oldest first.
func couldNotGive(t ledger.PlanTask, ts []ledger.ProjectTask) bool {
	if t.State != ledger.PlanReady {
		return false
	}
	if t.Undelivered > 0 {
		return true
	}
	last := lastRun(t.ID, ts)
	if !t.RetryAt.IsZero() && (last == nil || !last.Closed.After(t.RetryAt)) {
		return false // DispatchPlanTask set it
	}
	return last != nil && slices.Contains([]string{outcomeUndelivered, "lost", "stale"}, last.Outcome) || notThrough.MatchString(t.Note)
}

// heldBack says that fleetd does not hand a plan task out by itself: its last hand-out failed and nothing counted that,
// so nobody knows whether its work was given out by another way meanwhile. Failures that are counted have their own limits.
func heldBack(t ledger.PlanTask, ts []ledger.ProjectTask) bool {
	return t.Undelivered == 0 && t.Tries == 0 && t.Handoff == "" && couldNotGive(t, ts) // one sent back by a merge has a handoff
}

// lastRun is the newest task of a plan task that is no review of fleetd's.
func lastRun(item string, ts []ledger.ProjectTask) *ledger.ProjectTask {
	for i := len(ts) - 1; i >= 0; i-- {
		if ts[i].Item == item && ts[i].Assigner != fleetdAgent {
			return &ts[i]
		}
	}
	return nil
}
