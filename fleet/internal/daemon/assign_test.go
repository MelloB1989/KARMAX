package daemon

import (
	"context"
	"strconv"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// The operator's assignment stays, whichever of the two came first.
func TestALeadNeverTakesAnAgentFromTheOperator(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	ctx := context.Background()
	for i := range 300 {
		agent := []string{"agent-01", "agent-02", "agent-03"}[i%3]
		op, lead := "op-"+strconv.Itoa(i), "lead-"+strconv.Itoa(i)
		if i%2 == 0 {
			lead = op // the same id, too
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var opErr error
		wg.Add(2)
		go func() { defer wg.Done(); <-start; opErr = f.Assign(ctx, agent, op, "operator", "", t0) }()
		go func() { defer wg.Done(); <-start; _ = f.AssignFree(ctx, agent, lead, "lead-shop", "", t0) }()
		close(start)
		wg.Wait()
		tk, err := f.db.Task(op)
		if opErr != nil || err != nil || tk.Assigner != "operator" || !tk.AdminWork || !tk.Closed.IsZero() || f.State(agent).Task != op {
			t.Fatalf("round %d: %+v on %q, %v %v", i, tk, f.State(agent).Task, opErr, err)
		}
		if err := f.Close(agent, op, "done", "", "", t0); err != nil {
			t.Fatal(err)
		}
		set(f, agent, func(s *reconcile.State) { s.Task, s.Done = "", false }) // as after its rotation
	}
}
