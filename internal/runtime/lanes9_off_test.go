package runtime

import (
	"testing"
	"time"
)

// With the switch off a restart bounds attempts as it did before the lanes: a
// turn cut for the second time is taken up a third time.
func TestWithTheSwitchOffATurnCutTwiceIsTakenUpAgain(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	rt, _ := laneRuntime(t)
	cutRow(t, rt, "e", "op", "what is on today", "")
	if _, err := rt.store.DB().Exec(`UPDATE agent_turns SET attempt = 2 WHERE event_id = 'e'`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	rt.resumeInterruptedTurns()
	row, _, err := rt.store.AgentTurnByEvent("e")
	if err != nil {
		t.Fatal(err)
	}
	if row.Attempt != 3 {
		t.Errorf("given up at attempt %d (status %s, %q); before the lanes it was taken up a third time", row.Attempt, row.Status, row.Error)
	}
}
