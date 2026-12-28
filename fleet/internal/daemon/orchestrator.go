package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
)

type aboutKey struct{}

// aboutQuestion is ctx for sending the escalation of a question: held, it is
// worth sending only while the question waits (ledger.Relay.About).
func aboutQuestion(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, aboutKey{}, id)
}

func aboutOf(ctx context.Context) int64 {
	id, _ := ctx.Value(aboutKey{}).(int64)
	return id
}

// orchestratorEvery is how often fleetd looks whether the orchestrator's
// session is there. One missing at two looks in a row is not restarting.
const orchestratorEvery = 5 * time.Minute

// orchestratorWatch is what the looks found. Only the tick uses it.
type orchestratorWatch struct {
	looked, missing time.Time
	warned          bool
}

// checkOrchestrator warns you, once until it is back, that no session has the
// name in orchestrator.name, which reports and escalations are sent to.
func (f *Fleet) checkOrchestrator(ctx context.Context, name string, b Box, now time.Time) {
	r, ok := b.(interface {
		Reachable(ctx context.Context, name string) error
	})
	w := &f.orch
	if !ok || now.Sub(w.looked) < orchestratorEvery {
		return
	}
	w.looked = now
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := r.Reachable(ctx, name)
	switch {
	case err == nil:
		w.missing, w.warned = time.Time{}, false
	case !errors.Is(err, agent.ErrNoSession) && !errors.Is(err, agent.ErrSharedName):
		f.Log("look for the orchestrator's session: %v", err) // says nothing about whether it is there
	case w.missing.IsZero():
		w.missing = now
		f.Log("orchestrator.name is %q: %v", name, err)
	case !w.warned:
		w.warned = true
		f.alert(ctx, name, fmt.Sprintf("orchestrator.name is %q, but %v: messages to it are held. Name its session exactly that, or change orchestrator.name", name, err))
	}
}
