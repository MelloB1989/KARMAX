package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// A round that was shown nothing leaves words that are the group's own, though
// the next one is in a new session; a round that read something does not.
func TestTheWordsOfARoundAreFromWhatItWasShown(t *testing.T) {
	for goal, own := range map[string]bool{"Fix it.": true, "please read": false} {
		rt := review20Runtime(t, 0)
		rt.harness.Shutdown()
		rt.cfg.Harness.Kinds = map[string]config.HarnessKindConfig{"task": {MaxTurns: 1}}
		rt.harness = rt.startHarness()
		t.Cleanup(func() { rt.harness.Shutdown() })
		made := asked(t, rt, "1", "1@g.us", func(e bus.Event) { e.Payload["audience"] = "group" })
		who, _ := rt.howtoAsker(made)
		task, err := rt.store.CreateTask(store.Task{ID: "t-round", AgentID: packAgent, Title: "t", Goal: goal, ChannelID: "me", Target: "1@g.us", RequestID: made.RequestID,
			Source: memory.Told(memory.WithSource(context.Background(), who.Source()))})
		if err != nil {
			t.Fatal(err)
		}
		after, _ := review21Round(t, rt, task.ID)
		if after, _, err = rt.store.GetTask(task.ID); err != nil || after.Progress == "" {
			t.Fatalf("%q: no progress: %+v, %v", goal, after, err)
		}
		turn := new(memory.Turn)
		turn.StartFrom(after.Source)
		if s := who.Source().AfterTurn(memory.InTurn(context.Background(), turn)); review20Own(s) != own {
			t.Errorf("%q: apart %v, unsure %v, want its own: %v; source %q", goal, s.Apart, s.Unsure, own, after.Source)
		}
	}
}
