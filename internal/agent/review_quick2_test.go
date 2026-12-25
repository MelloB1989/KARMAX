package agent

import (
	"testing"
)

// The runtime announces what the router has not read when the router starts
// (runtime.go startAgentRouter), and it starts the router before the agents
// (runtime.go Start: startAgentRouter, then agents.StartAll). An announcement
// made before the agent starts must reach its lanes.
func TestReviewAMessageAnnouncedBeforeTheAgentStartsReachesItsLanes(t *testing.T) {
	left := says("friend", "left in the log by the process before")
	r := laneAgent(t, "2s", func(a *Agent) {
		a.SetItemResolver(reviewPlacer().place)
		a.Coming(left) // announceUnread, before agents.StartAll
	})
	l := r.a.laneSet()
	l.mu.Lock()
	n := len(l.coming)
	l.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d of 1 announcement reached the lanes", n)
	}
}
