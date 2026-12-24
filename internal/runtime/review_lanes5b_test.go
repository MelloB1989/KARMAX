package runtime

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

func cutTurn(t *testing.T, rt *KarmaxRuntime, id, text, began string) {
	t.Helper()
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": text})
	e.ID, e.Timestamp = id, time.Now().Add(-time.Minute)
	raw, _ := json.Marshal(e)
	_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + id, AgentID: "a", EventID: id, EventKind: string(e.Kind),
		EventJSON: string(raw), Attempt: 1, StartedAt: e.Timestamp})
	must(t, err)
	must(t, rt.store.MarkTurnActed(id, began))
}

// A turn answered with comms.send in its own chat, and the daemon stopped
// before the row was closed. main closes it without a word.
func TestATurnThatHadRepliedIsNotReportedAsCut(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	rt, _ := laneRuntime(t)
	cutTurn(t, rt, "e", "what time is it in Tokyo", "comms.send")
	saidAt(t, rt.store, "out", "op", "Ten past nine.", time.Now().Add(-30*time.Second))
	rt.resumeInterruptedTurns()
	row, _, err := rt.store.AgentTurnByEvent("e")
	must(t, err)
	notes, err := rt.store.ListNotifications(5)
	must(t, err)
	if row.Status != store.TurnOK || len(notes) != 0 {
		t.Errorf("answered, yet its row says %q and the operator is told: %v", row.Status, notes)
	}
}

// Two turns cut by one crash: both closed, so both told of.
func TestEachTurnACrashCutIsToldOf(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	rt, _ := laneRuntime(t)
	cutTurn(t, rt, "e1", "send the invoice to north", "billing.send")
	cutTurn(t, rt, "e2", "send the invoice to south", "billing.send")
	rt.resumeInterruptedTurns()
	notes, err := rt.store.ListNotifications(9)
	must(t, err)
	all := ""
	for _, n := range notes {
		all += n.Body + "\n"
	}
	for _, who := range []string{"north", "south"} {
		if !strings.Contains(all, who) {
			t.Errorf("the turn about %s is closed for ever and nobody is told; told:\n%s", who, all)
		}
	}
}
