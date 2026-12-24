package runtime

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// What a restart takes up again is as old as what the router would still hand
// over, and no older. The rest is closed, and the operator is told which it was.
func TestARestartTakesUpNothingTooOldToAnswer(t *testing.T) {
	rt, _ := laneRuntime(t)
	left := func(id string, kind bus.EventKind, age time.Duration, text string) {
		e := bus.NewEvent(kind, "a", map[string]any{"channel_id": "op", "channel_type": "whatsapp", "content": text})
		e.ID, e.Timestamp = id, time.Now().Add(-age)
		raw, _ := json.Marshal(e)
		_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + id, AgentID: "a", EventID: id, EventKind: string(kind),
			EventJSON: string(raw), Attempt: 1, StartedAt: e.Timestamp})
		must(t, err)
	}
	left("fresh", bus.EventCommsMessage, 5*time.Minute, "asked just now")
	left("old", bus.EventCommsMessage, 3*time.Hour, "asked this morning")
	left("older", bus.EventCommsMessage, 5*time.Hour, "asked before that")
	left("job", bus.EventScheduledJob, 3*time.Hour, "a job of this morning")

	rt.resumeInterruptedTurns()

	for id, resumed := range map[string]bool{"fresh": true, "job": true, "old": false, "older": false} {
		row, _, err := rt.store.AgentTurnByEvent(id)
		must(t, err)
		if got := row.Attempt == 2; got != resumed {
			t.Errorf("%s resumed: %v, want %v", id, got, resumed)
		}
		if !resumed && (row.Status != store.TurnFailed || !strings.Contains(row.Error, "too old")) {
			t.Errorf("%s is closed as %s: %q", id, row.Status, row.Error)
		}
	}
	notes, err := rt.store.ListNotifications(5)
	must(t, err)
	if len(notes) != 1 {
		t.Fatalf("%d notices, want one", len(notes))
	}
	for text, want := range map[string]bool{"asked this morning": true, "asked before that": true, "asked just now": false} {
		if strings.Contains(notes[0].Body, text) != want {
			t.Errorf("the notice names %q: %v, want %v\n%s", text, !want, want, notes[0].Body)
		}
	}
	// And which chat each was from: the operator's own here, "you".
	if strings.Count(notes[0].Body, "• you: ") != 2 {
		t.Errorf("the chats are not named:\n%s", notes[0].Body)
	}
}
