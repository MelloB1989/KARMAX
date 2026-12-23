package runtime

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// What a restart does with the messages a chat was waiting on: each case is
// what was on disk, and which message had its answer.
func TestARestartClosesOnlyWhatWasAnswered(t *testing.T) {
	base := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	at := func(s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }
	type msg struct {
		id, chat   string
		start, end float64 // end 0: still open when it died
	}
	for name, c := range map[string]struct {
		turns   []msg
		answers map[string][]float64 // by chat
		resumed map[string]bool      // of those open
	}{
		"the chat was answered an hour before": {
			[]msg{{"new", "op", 0, 0}}, map[string][]float64{"op": {-3600}}, map[string]bool{"new": true}},
		"it was answered": {
			[]msg{{"new", "op", 0, 0}}, map[string][]float64{"op": {20}}, map[string]bool{"new": false}},
		"it was answered in the second it came": {
			[]msg{{"new", "op", 0.4, 0}}, map[string][]float64{"op": {0}}, map[string]bool{"new": false}},
		"it came while the one before was answered, and then began": {
			[]msg{{"old", "op", 0, 30.6}, {"new", "op", 10, 0}}, map[string][]float64{"op": {30}}, map[string]bool{"new": true}},
		"it waited, and then was answered": {
			[]msg{{"old", "op", 0, 30.6}, {"new", "op", 10, 0}}, map[string][]float64{"op": {30, 50}}, map[string]bool{"new": false}},
		"it still waited behind one that had spoken": {
			[]msg{{"old", "op", 0, 0}, {"new", "op", 10, 0}}, map[string][]float64{"op": {30}}, map[string]bool{"old": false, "new": true}},
		"another chat's turn is no reason to wait": {
			[]msg{{"old", "op2", 0, 60}, {"new", "op", 10, 0}}, map[string][]float64{"op": {30}}, map[string]bool{"new": false}},
	} {
		t.Run(name, func(t *testing.T) {
			rt := loopRuntime(t)
			rt.agents = agent.NewRegistry(bus.NewLog(rt.store, "", zap.NewNop()), rt.store, zap.NewNop())
			if _, err := rt.agents.Register(agent.AgentDef{ID: "a"}, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			for _, m := range c.turns {
				e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": m.chat, "content": "a question"})
				e.ID = m.id
				raw, _ := json.Marshal(e)
				row := store.AgentTurn{ID: "t-" + m.id, AgentID: "a", EventID: m.id, EventKind: string(e.Kind), EventJSON: string(raw), Attempt: 1, StartedAt: at(m.start)}
				if _, err := rt.store.StartAgentTurn(row); err != nil {
					t.Fatal(err)
				}
				if m.end > 0 {
					if err := rt.store.FinishAgentTurn(m.id, store.TurnOK, ""); err != nil {
						t.Fatal(err)
					}
					if _, err := rt.store.DB().Exec(`UPDATE agent_turns SET finished_at = ? WHERE event_id = ?`, at(m.end), m.id); err != nil {
						t.Fatal(err)
					}
				}
			}
			for chat, times := range c.answers {
				for _, s := range times {
					id := chat + at(s).String()
					if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: chat, ChannelType: "whatsapp",
						Direction: "outbound", Content: "an answer"}); err != nil {
						t.Fatal(err)
					}
					// The record stamps a message itself, to the second.
					if _, err := rt.store.DB().Exec(`UPDATE channel_messages SET created_at = ? WHERE id = ?`,
						at(s).UTC().Format("2006-01-02 15:04:05"), id); err != nil {
						t.Fatal(err)
					}
				}
			}
			rt.resumeInterruptedTurns()
			for id, want := range c.resumed {
				row, _, err := rt.store.AgentTurnByEvent(id)
				if err != nil {
					t.Fatal(err)
				}
				if got := row.Attempt == 2; got != want {
					t.Errorf("%s resumed: %v, want %v (its row says %q)", id, got, want, row.Status)
				}
			}
		})
	}
}
