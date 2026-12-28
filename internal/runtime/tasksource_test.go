package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// What a task carries is its maker's: known when the maker was, marked when not.
func TestATaskCarriesWhatItsMakerWasShown(t *testing.T) {
	rt := sessionRuntime(t)
	group := memory.ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now())
	direct := memory.ChatSource("slack", "w", "D1", "u", "m", time.Now())
	for what, x := range map[string]struct {
		saw   []memory.Source
		apart bool
	}{"nothing else": {nil, false}, "a direct chat": {[]memory.Source{direct}, true}} {
		ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
		for _, s := range x.saw {
			memory.Saw(ctx, s)
		}
		res, err := (&taskCreateTool{ref: &harnessRef{rt: rt}, agentID: "a"}).Execute(ctx, map[string]any{"title": what, "goal": what})
		if err != nil || res.IsError {
			t.Fatalf("%s: %+v, %v", what, res, err)
		}
		open, err := rt.store.ListTasks(store.TaskOpen, 50)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, task := range open {
			if task.Goal != what {
				continue
			}
			found = true
			shown := new(memory.Turn)
			shown.StartFrom(task.Source)
			if s := group.AfterTurn(memory.InTurn(context.Background(), shown)); s.Apart != x.apart || s.Unsure {
				t.Errorf("%s: apart %v, unsure %v, from %s", what, s.Apart, s.Unsure, task.Source)
			}
		}
		if !found {
			t.Errorf("%s: no such task", what)
		}
	}
}
