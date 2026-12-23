package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// sweeps answers one prepared sweep after another, the last one for ever.
type sweeps struct {
	work.Owners
	out []work.Swept
	err error
}

func (s *sweeps) Sweep(context.Context, work.Sweep) (work.Swept, error) {
	out := s.out[0]
	if len(s.out) > 1 {
		s.out = s.out[1:]
	}
	return out, s.err
}

func TestASweepThatRepeatsItselfIsSaidOnce(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	died := func(id string, epoch int) work.Item {
		it := work.Item{ID: id}
		it.Epoch += int64(epoch)
		return it
	}
	f := &sweeps{out: []work.Swept{
		{Redeliver: []work.Item{died("w_1", 1)}},
		{Redeliver: []work.Item{died("w_1", 1), died("w_2", 1)}}, // a later sweep has news too
		{Redeliver: []work.Item{died("w_1", 1), died("w_2", 1)}},
		{Redeliver: []work.Item{died("w_1", 2)}}, // claimed, and died again
	}}
	s := &workSweeper{svc: f, log: zap.New(core)}
	for i, want := range []int{1, 2, 2, 3} {
		s.sweep(t.Context())
		if logs.Len() != want {
			t.Fatalf("after sweep %d: %d lines, want %d", i+1, logs.Len(), want)
		}
	}
	// A sweep that fails halfway has still done what it returns.
	f.out, f.err = []work.Swept{{Stuck: []work.Item{died("w_3", 1)}}}, errors.New("disk full")
	s.sweep(t.Context())
	if logs.FilterField(zap.String("item", "w_3")).Len() != 1 {
		t.Error("what a failed sweep returned was lost")
	}
}

func TestWhoIsAlive(t *testing.T) {
	rt := workRuntime(t)
	turn := func(event string) {
		t.Helper()
		if ok, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + event, AgentID: "a", EventID: event, EventKind: "k", EventJSON: "{}", StartedAt: time.Now()}); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	turn("running")
	turn("ended")
	if err := rt.store.FinishAgentTurn("ended", store.TurnOK, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run1", "run2"} {
		if err := rt.store.StartLoopRun(store.LoopRun{ID: id, Loop: id, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.store.FinishLoopRun("run2", "run2", "ok", "", 1, nil); err != nil {
		t.Fatal(err)
	}
	task := func(status string) string {
		t.Helper()
		made, err := rt.store.CreateTask(store.Task{AgentID: "a", Title: "x", Goal: "x"})
		if err == nil {
			err = rt.store.SetTaskStatus(made.ID, status)
		}
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	open, over := task(store.TaskWorking), task(store.TaskDone)

	for _, tc := range []struct {
		kind work.OwnerKind
		ids  []string
		want work.Liveness
	}{
		{work.Orchestrator, []string{"running"}, work.Alive},
		{work.Orchestrator, []string{"ended"}, work.Dead},
		{work.Orchestrator, []string{"never heard of"}, work.LifeUnknown},
		{work.Orchestrator, []string{"ended", "running"}, work.Alive},
		{work.Orchestrator, []string{"ended", "never heard of"}, work.LifeUnknown},
		{work.Orchestrator, nil, work.LifeUnknown},
		{work.Loop, []string{"run1"}, work.Alive},
		{work.Loop, []string{"run2"}, work.Dead},
		{work.Task, []string{open}, work.Alive},
		{work.Task, []string{over}, work.Dead},
		{work.Fleet, []string{"f1"}, work.LifeUnknown},
	} {
		if got := rt.workAlive(t.Context(), work.Item{Owner: work.Owner{Kind: tc.kind, Sessions: tc.ids}}); got != tc.want {
			t.Errorf("%s %v: %v, want %v", tc.kind, tc.ids, got, tc.want)
		}
	}
}

// With claims enforced an item without an owner goes to the orchestrator's
// next turn, and one that owner after owner died on to the operator: once for
// each state of the item, over restarts and failures too.
func TestAnOwnerlessItemGetsAnOwnerOnce(t *testing.T) {
	st := workRuntime(t).store
	a, b, c := work.Item{ID: "w_1", Status: work.Active, Epoch: 1, DeadOwners: 1}, work.Item{ID: "w_2", Status: work.Blocked, Epoch: 1, DeadOwners: 1},
		work.Item{ID: "w_3", Title: "the lift", Status: work.Blocked, Epoch: 3, DeadOwners: 3}
	now := map[string]work.Item{"w_1": a, "w_2": b, "w_3": c}
	f := &sweeps{out: []work.Swept{{Redeliver: []work.Item{a}, TakenOver: []work.Item{b}, Stuck: []work.Item{c}}}}
	var woken, told []string
	broken := errors.New("the bus is closed")
	newSweeper := func() *workSweeper {
		return &workSweeper{svc: f, log: zap.NewNop(), hands: &workHands{st: st,
			get:  func(_ context.Context, id string) (work.Item, error) { return now[id], nil },
			wake: func(id, _, _, about string) error { woken = append(woken, id+"\n"+about); return broken },
			tell: func(title, _ string) error { told = append(told, title); return broken }}}
	}
	s := newSweeper()
	s.sweep(t.Context())
	if len(woken) != 1 || len(told) != 1 || !strings.Contains(woken[0], "w_1") || !strings.Contains(woken[0], "w_2") || strings.Contains(woken[0], "w_3") || !strings.Contains(told[0], "the lift") {
		t.Fatalf("woken %q told %q", woken, told)
	}
	broken, f.out = nil, []work.Swept{{}} // the sweep names each of them only once
	s.sweep(t.Context())
	if len(woken) != 2 || woken[1] != woken[0] || len(told) != 2 {
		t.Fatalf("what failed was not tried again: %q %q", woken, told)
	}
	f.out = []work.Swept{{Redeliver: []work.Item{a}, TakenOver: []work.Item{b}, Stuck: []work.Item{c}}} // and one that repeats itself
	s.sweep(t.Context())
	newSweeper().sweep(t.Context())
	if len(woken) != 2 || len(told) != 2 {
		t.Fatalf("done twice: %q %q", woken, told)
	}
	died := a
	died.Epoch, died.DeadOwners = 2, 2
	now["w_1"] = died
	f.out = []work.Swept{{Redeliver: []work.Item{died}}}
	s.sweep(t.Context())
	if len(woken) != 3 {
		t.Error("a new death of the item was not seen to")
	}
	claimed := died
	claimed.Epoch = 5
	f.out = []work.Swept{{Redeliver: []work.Item{{ID: "w_2", Status: work.Active, Epoch: 4}}}}
	now["w_2"] = claimed
	s.sweep(t.Context())
	if len(woken) != 3 {
		t.Error("a turn for an item somebody has by now")
	}
}

func TestShadowWakesNobody(t *testing.T) {
	for _, tc := range []struct{ mode, claims string }{{"shadow", "1"}, {"on", ""}, {"on", "1"}} {
		t.Setenv("KARMAX_WORK", tc.mode)
		t.Setenv("KARMAX_WORK_CLAIMS", tc.claims)
		rt := workRuntime(t)
		s := rt.newSweeper()
		if acts := s.hands != nil; acts != (tc.mode == "on" && tc.claims == "1") {
			t.Errorf("%+v: acts %v", tc, acts)
		}
	}
}
