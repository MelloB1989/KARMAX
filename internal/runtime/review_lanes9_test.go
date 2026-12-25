package runtime

import (
	"testing"
	"time"
)

// With the switch off a restart does what it did before the lanes: a turn cut
// for the second time is taken up once more, and given up at the third.
func TestReviewLanes9OffAMessageCutTwiceIsTakenUp(t *testing.T) {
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
	notes, err := rt.store.ListNotifications(20)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("status %s, attempt %d, error %q, notices %d", row.Status, row.Attempt, row.Error, len(notes))
	if row.Attempt != 3 {
		t.Error("given up, and before the lanes it was taken up a third time")
	}
}
