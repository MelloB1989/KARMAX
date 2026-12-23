package runtime

import (
	"context"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// workSweeper lets expired leases go and purges what is past keeping. A sweep
// may name the same item again until somebody has seen to it, so every answer
// is taken in full and what was already said about an item is not said twice.
//
// In shadow nobody is woken: what a sweep asks for is only logged, and no item
// is marked as told, because nobody was.
type workSweeper struct {
	svc   work.Owners
	alive func(context.Context, work.Item) work.Liveness
	log   *zap.Logger
	said  map[string]int64 // what was asked for an item -> its epoch then
}

func (s *workSweeper) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep(ctx)
		}
	}
}

func (s *workSweeper) sweep(ctx context.Context) {
	// Unpushed work is unknown here, which never takes an item from the operator.
	out, err := s.svc.Sweep(ctx, work.Sweep{Alive: s.alive})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("could not sweep the work items", zap.Error(err)) // what it did before that still counts
	}
	said := map[string]int64{}
	for _, l := range []struct {
		asks  string
		items []work.Item
	}{
		{"its turn died; deliver its event once more", out.Redeliver},
		{"its owner died; the orchestrator has it", out.TakenOver},
		{"three owners died; tell the operator", out.Stuck},
		{"its fold crashed; it is done again", out.Unfolded},
	} {
		for _, it := range l.items {
			key := l.asks + " " + it.ID
			said[key] = int64(it.Epoch)
			if epoch, ok := s.said[key]; !ok || epoch != int64(it.Epoch) {
				s.log.Info("work: "+l.asks, zap.String("item", it.ID), zap.Int64("epoch", int64(it.Epoch)))
			}
		}
	}
	if err == nil {
		s.said = said
	}
}

// workAlive says whether an item's owner still runs. One live session is
// enough, and only sessions known to have ended make it dead.
func (rt *KarmaxRuntime) workAlive(_ context.Context, it work.Item) work.Liveness {
	life := work.Dead
	for _, id := range it.Owner.Sessions {
		switch rt.sessionAlive(it.Owner.Kind, id) {
		case work.Alive:
			return work.Alive
		case work.LifeUnknown:
			life = work.LifeUnknown
		}
	}
	if len(it.Owner.Sessions) == 0 {
		return work.LifeUnknown
	}
	return life
}

// sessionAlive looks a session up where its kind keeps its own record: a turn
// by its event or harness session, a loop run and a task by their ids. Fleet
// agents are fleetd's, which the daemon does not ask, so they are unknown.
func (rt *KarmaxRuntime) sessionAlive(kind work.OwnerKind, id string) work.Liveness {
	if rt.harness != nil && rt.harness.Busy(id) {
		return work.Alive
	}
	status, found, err := "", false, error(nil)
	switch kind {
	case work.Orchestrator:
		var t store.AgentTurn
		t, found, err = rt.store.AgentTurnByEvent(id)
		status = t.Status
	case work.Loop:
		status, found, err = rt.store.LoopRunStatus(id)
	case work.Task:
		var t store.Task
		t, found, err = rt.store.GetTask(id)
		status = t.Status
	}
	if err != nil || !found {
		return work.LifeUnknown
	}
	switch {
	case kind != work.Task && status == store.TurnRunning: // loop runs use the same word
		return work.Alive
	case kind != work.Task:
		return work.Dead
	}
	switch status {
	case store.TaskDone, store.TaskFailed, store.TaskCancelled:
		return work.Dead
	}
	return work.Alive // open, blocked or paused: it is still the task's
}
