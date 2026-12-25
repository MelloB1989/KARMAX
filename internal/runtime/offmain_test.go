package runtime

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// cutRow is the journal's row of a turn a restart cut, as the version that ran
// left it. began is what the lanes wrote down it had begun ("" off: the off
// path writes nothing down).
func cutRow(t *testing.T, rt *KarmaxRuntime, id, chat, text, began string) {
	t.Helper()
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": chat, "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": text})
	e.ID, e.Timestamp = id, time.Now().Add(-time.Minute)
	raw, _ := json.Marshal(e)
	_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + id, AgentID: "a", EventID: id, EventKind: string(e.Kind),
		EventJSON: string(raw), Attempt: 1, StartedAt: e.Timestamp})
	must(t, err)
	if began != "" {
		must(t, rt.store.MarkTurnActed(id, began))
	}
}

// What a restart made of a cut turn: taken up again, closed without a word, or
// closed and told of.
func afterRestart(t *testing.T, rt *KarmaxRuntime, id, about string) string {
	t.Helper()
	row, _, err := rt.store.AgentTurnByEvent(id)
	must(t, err)
	notes, err := rt.store.ListNotifications(50)
	must(t, err)
	told := 0
	for _, n := range notes {
		if strings.Contains(n.Body, about) {
			told++
		}
	}
	switch {
	case (row.Attempt == 2 || reachedLane(t, rt, id)) && told == 0:
		return "resumed"
	case row.Status == store.TurnOK && told == 0:
		return "closed"
	case row.Attempt == 1 && told == 1:
		return "told"
	}
	return "status " + row.Status + ", attempt " + string(rune('0'+row.Attempt)) + ", told " + string(rune('0'+told))
}

// With KARMAX_COALESCE off the restart is main's for every kind of cut turn.
// The off path writes nothing down while a turn runs (agent.actsOnce), so a
// turn cut after a read, after a tool that acts or after a session's shell
// command is left as one cut before anything: taken up again, as main does.
// What main still lacks there is listed in the agent package
// (review_lanes5b_test.go, offStillMissing).
func TestOffRestartIsMainsForEveryKindOfCutTurn(t *testing.T) {
	for _, c := range []struct {
		kind  string
		setup func(t *testing.T, rt *KarmaxRuntime)
		want  map[string]string // event -> outcome
	}{
		{"cut before anything", func(t *testing.T, rt *KarmaxRuntime) { cutRow(t, rt, "e", "op", "what is on today", "") },
			map[string]string{"e": "resumed"}},
		{"cut after a tool that only reads", func(t *testing.T, rt *KarmaxRuntime) { cutRow(t, rt, "e", "op", "find the invoice", "") },
			map[string]string{"e": "resumed"}},
		{"cut after a tool that acts", func(t *testing.T, rt *KarmaxRuntime) { cutRow(t, rt, "e", "op", "send the invoice", "") },
			map[string]string{"e": "resumed"}},
		{"cut after the reply was sent", func(t *testing.T, rt *KarmaxRuntime) {
			cutRow(t, rt, "e", "op", "what time is it in Tokyo", "")
			saidAt(t, rt.store, "out", "op", "Ten past nine.", time.Now().Add(-30*time.Second))
		}, map[string]string{"e": "closed"}},
		{"cut after a shell command of the session", func(t *testing.T, rt *KarmaxRuntime) { cutRow(t, rt, "e", "op", "deploy the site", "") },
			map[string]string{"e": "resumed"}},
		{"two chats cut by one stop", func(t *testing.T, rt *KarmaxRuntime) {
			cutRow(t, rt, "n", "op", "send the invoice to north", "")
			cutRow(t, rt, "s", "op-2", "send the invoice to south", "")
		}, map[string]string{"n": "resumed", "s": "resumed"}},
		{"a row the live version (5a3ae8e3) left", func(t *testing.T, rt *KarmaxRuntime) {
			// It had no acted column; the migration gives its rows ''.
			e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": "what is on today"})
			e.ID, e.Timestamp = "e", time.Now().Add(-time.Minute)
			raw, _ := json.Marshal(e)
			_, err := rt.store.DB().Exec(`INSERT INTO agent_turns (id, agent_id, event_id, event_kind, event_json, status, attempt, started_at) VALUES ('t-e', 'a', 'e', ?, ?, 'running', 1, ?)`,
				string(e.Kind), string(raw), e.Timestamp.UTC()) // as the store writes it
			must(t, err)
		}, map[string]string{"e": "resumed"}},
	} {
		t.Run(c.kind, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", "")
			rt, _ := laneRuntime(t)
			c.setup(t, rt)
			time.Sleep(5 * time.Millisecond)
			resumeStarted(t, rt)
			for id, want := range c.want {
				if got := afterRestart(t, rt, id, "turn "+id); got != want {
					t.Errorf("%s: %s, main's is %s", id, got, want)
				}
			}
		})
	}
}

// On and off meet once: rows one left are read by the other, and nothing is
// answered twice or left silent.
func TestTheSwitchTurnedOverOpenRows(t *testing.T) {
	t.Run("off, over rows the lanes marked", func(t *testing.T) {
		t.Setenv("KARMAX_COALESCE", "")
		rt, _ := laneRuntime(t)
		cutRow(t, rt, "began", "op", "send the invoice to north", "billing.send")
		cutRow(t, rt, "replied", "op-2", "what time is it in Tokyo", "comms.send")
		saidAt(t, rt.store, "out", "op-2", "Ten past nine.", time.Now().Add(-30*time.Second))
		cutRow(t, rt, "fresh", "op-3", "what is on today", "")
		time.Sleep(5 * time.Millisecond)
		resumeStarted(t, rt)
		for id, want := range map[string]string{"began": "told", "replied": "closed", "fresh": "resumed"} {
			if got := afterRestart(t, rt, id, "turn "+id); got != want {
				t.Errorf("%s: %s, want %s", id, got, want)
			}
		}
	})
	t.Run("on, over rows the off path left", func(t *testing.T) {
		t.Setenv("KARMAX_COALESCE", "1ns")
		rt, _ := laneRuntime(t)
		cutRow(t, rt, "fresh", "op", "what is on today", "")
		cutRow(t, rt, "replied", "op-2", "what time is it in Tokyo", "")
		saidAt(t, rt.store, "out", "op-2", "Ten past nine.", time.Now().Add(-30*time.Second))
		time.Sleep(5 * time.Millisecond)
		resumeStarted(t, rt)
		for id, want := range map[string]string{"fresh": "resumed", "replied": "closed"} {
			if got := afterRestart(t, rt, id, "turn "+id); got != want {
				t.Errorf("%s: %s, want %s", id, got, want)
			}
		}
	})
}
