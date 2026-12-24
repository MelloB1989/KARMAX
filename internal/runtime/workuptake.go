package runtime

import (
	"context"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"go.uber.org/zap"
)

// workBeginWait is how long an owner has to take a question up before
// today's route has it (KARMAX_WORK_BEGIN_WAIT): zero for the desk's own
// minute, below zero ("off") for no such wait.
func workBeginWait(get func(string) string) time.Duration {
	v := strings.TrimSpace(get("KARMAX_WORK_BEGIN_WAIT"))
	if v == "off" {
		return -1
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// workUptake says, from the owner's own state, what it is doing with a
// question it was given as delivery at given (zero: not given yet). What
// the daemon cannot read is NotKnown.
func (rt *KarmaxRuntime) workUptake(_ context.Context, it work.Item, delivery string, given time.Time) workclaim.Uptake {
	if len(it.Owner.Sessions) == 0 {
		return workclaim.NotKnown
	}
	session := it.Owner.Sessions[len(it.Owner.Sessions)-1]
	switch it.Owner.Kind {
	case work.Task:
		t, found, err := rt.store.GetTask(session)
		if err != nil || !found {
			return workclaim.NotKnown
		}
		switch t.Status {
		case store.TaskDone, store.TaskFailed, store.TaskCancelled:
			return workclaim.Gone
		}
		began, running, full := rt.taskRounds.state(session)
		switch {
		case running && !given.IsZero() && !began.Before(given):
			return workclaim.Working // a round that began after it was given reads it
		case !running && full:
			return workclaim.Full // every slot is busy with other tasks
		}
		return workclaim.NotBegun
	case work.Orchestrator:
		if delivery == "" {
			return workclaim.NotBegun
		}
		t, found, err := rt.store.AgentTurnByEvent("work:" + delivery)
		switch {
		case err != nil:
			return workclaim.NotKnown
		case !found:
			return workclaim.NotBegun
		case t.Status == store.TurnRunning:
			return workclaim.Working
		}
		return workclaim.Gone // its turn ended without an answer
	case work.Loop:
		switch rt.sessionAlive(work.Loop, session) {
		case work.Alive:
			return workclaim.Working
		case work.Dead:
			return workclaim.Gone
		}
	}
	return workclaim.NotKnown
}

// workBeat sweeps the desk on the minute, with everything else beat does,
// and between beats at the earliest promise the desk knows is due.
func workBeat(ctx context.Context, desk *workclaim.Desk, log *zap.Logger, beat func(context.Context)) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		var due <-chan time.Time
		var timer *time.Timer
		if n := desk.Next(); !n.IsZero() {
			timer = time.NewTimer(max(time.Until(n), time.Second))
			due = timer.C
		}
		select {
		case <-ctx.Done():
		case <-t.C:
			beat(ctx)
		case <-due:
			if err := desk.Tick(ctx); err != nil && ctx.Err() == nil {
				log.Warn("work: not every owner could be told; trying again", zap.Error(err))
			}
		case <-desk.Woken():
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}
