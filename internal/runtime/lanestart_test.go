package runtime

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// The start-up recovery beside the lanes.

func laneRuntime(t *testing.T) (*KarmaxRuntime, *agent.Agent) {
	t.Helper()
	rt := loopRuntime(t)
	rt.agents = agent.NewRegistry(bus.NewLog(rt.store, "", zap.NewNop()), rt.store, zap.NewNop())
	// A memory, or a turn it takes (resumeStarted) dies on the nil one.
	mem := memory.NewManager("a", "a", filepath.Join(t.TempDir(), "memory"), rt.store, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, mem, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats([]string{"op"})
	return rt, a
}

// answeredAnHourBefore is a new message in a chat with an old answer in it.
func answeredAnHourBefore(t *testing.T, rt *KarmaxRuntime, id string) (bus.Event, string) {
	t.Helper()
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": "a new question"})
	e.ID = id
	if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: "prev", ChannelID: "op", ChannelType: "whatsapp", Direction: "outbound", Content: "about something else"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.store.DB().Exec(`UPDATE channel_messages SET created_at = ?`, time.Now().Add(-time.Hour).UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(e)
	return e, string(raw)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Switched off and started once: what waited in a lane is resumed.
func TestWhatLanesHandBackIsResumed(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	rt, _ := laneRuntime(t)
	e, raw := answeredAnHourBefore(t, rt, "e1")
	_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t", AgentID: "a", EventID: e.ID, EventKind: string(e.Kind), EventJSON: raw, Attempt: 1})
	must(t, err)
	_, err = rt.store.AddLaneEvent(store.LaneEvent{EventID: e.ID, AgentID: "a", Lane: "op", EventJSON: raw})
	must(t, err)
	if n, err := rt.store.ReleaseLanes("a"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	time.Sleep(5 * time.Millisecond)
	resumeStarted(t, rt)
	if row, _, _ := rt.store.AgentTurnByEvent(e.ID); row.Attempt != 2 {
		t.Fatalf("not resumed: %+v", row)
	}
}

// Killed between the router's row and the lane's: it reaches a lane.
func TestAnEventKilledShortOfItsLaneReachesIt(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "1ns")
	rt, a := laneRuntime(t)
	e, _ := answeredAnHourBefore(t, rt, "e2")
	if !rt.openTurn(e) { // and the process dies here
		t.Fatal("not opened")
	}
	time.Sleep(5 * time.Millisecond)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	must(t, a.Start(ctx))
	rt.resumeInterruptedTurns()
	must(t, rt.routeToAgent(e)) // the bus hands it over again
	time.Sleep(50 * time.Millisecond)
	if st, err := rt.store.AddLaneEvent(store.LaneEvent{EventID: e.ID, AgentID: "probe", EventJSON: "{}"}); err != nil || st == store.LaneAdded {
		t.Fatalf("it never reached a lane: %s %v", st, err)
	}
}

// A turn the lanes have started for the third time is theirs: the recovery
// neither runs it nor calls it abandoned.
func TestATurnLanesAreRunningIsNotCalledAbandoned(t *testing.T) {
	rt, _ := laneRuntime(t)
	e, raw := answeredAnHourBefore(t, rt, "e3")
	_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t", AgentID: "a", EventID: e.ID, EventKind: string(e.Kind), EventJSON: raw, Attempt: 1})
	must(t, err)
	_, err = rt.store.AddLaneEvent(store.LaneEvent{EventID: e.ID, AgentID: "a", Lane: "op", EventJSON: raw})
	must(t, err)
	b := store.TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{e.ID}, Lanes: []string{"op"}}
	for range 3 {
		must(t, rt.store.StartTurnBatch(b))
	}
	time.Sleep(5 * time.Millisecond)
	rt.resumeInterruptedTurns()
	if notes, _ := rt.store.ListNotifications(5); len(notes) != 0 {
		t.Fatalf("told while it runs: %q %q", notes[0].Title, notes[0].Body)
	}
	if row, _, _ := rt.store.AgentTurnByEvent(e.ID); row.Status != store.TurnRunning || row.Attempt != 3 {
		t.Fatalf("its row: %+v", row)
	}
}
