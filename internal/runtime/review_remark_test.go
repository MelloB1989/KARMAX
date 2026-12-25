package runtime

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// A turn no start can hand on (its agent is not registered) is looked for
// during a day, not for as long as KARMAX is started once a day: then a
// message of last week is answered when the agent is back.
func TestReviewRemarkATurnNobodyTakesIsHistoryAfterADay(t *testing.T) {
	for name, lanes := range map[string]string{"off": "", "on": "1ns"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", lanes)
			rt, a := laneRuntime(t)
			// ages moves every mark 20 hours back: the next start is that much later.
			ages := func(id string) {
				row, _, err := rt.store.AgentTurnByEvent(id)
				must(t, err)
				if row.FinishedAt == nil {
					return
				}
				_, err = rt.store.DB().Exec(`UPDATE agent_turns SET finished_at = ? WHERE event_id = ?`, row.FinishedAt.Add(-20*time.Hour).UTC(), id)
				must(t, err)
			}
			e := bus.NewEvent(bus.EventScheduledJob, "gone", map[string]any{"job_id": "j", "prompt": "go"})
			e.ID = "left"
			raw, _ := json.Marshal(e)
			_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t", AgentID: "gone", EventID: e.ID, EventKind: string(e.Kind), EventJSON: string(raw), Attempt: 1, StartedAt: time.Now().Add(-time.Minute)})
			must(t, err)
			_, err = rt.store.StartAgentTurn(store.AgentTurn{ID: "t2", AgentID: "a", EventID: "ask", EventKind: agent.RequestAsk, EventJSON: "{", Attempt: 1, StartedAt: time.Now().Add(-time.Minute)})
			must(t, err)
			for range 7 {
				rt.resumeInterruptedTurns()
				ages("left")
				ages("ask")
			}
			_ = a
			turns, err := rt.store.ReapStaleTurns(time.Now(), 2)
			must(t, err)
			for _, x := range turns {
				t.Errorf("%s is still taken up at the eighth start, 140 hours on: %s, attempt %d", x.EventID, x.Status, x.Attempt)
			}
		})
	}
}
