package runtime

import (
	"context"
	"errors"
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
