package daemon

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// The review of relays to exactly one session: what fails here is a finding, what passes is a try that did not break it.

// cutMachine is a machine whose first relay picks a similar name and is cut before the gate's refusal is read.
type cutMachine struct {
	*machine
	cuts int
}

func (c *cutMachine) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if slices.Contains(argv, "-p") {
		c.mu.Lock()
		cut := c.cuts > 0
		if cut {
			c.cuts--
		}
		c.mu.Unlock()
		if cut {
			return []byte(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"SendMessage","input":{"to":%q}}]}}`+"\n", similar)), context.DeadlineExceeded
		}
	}
	return c.machine.Run(ctx, argv, stdin)
}

// Nobody has the message, for the gate lets no other name through: it has to come with the next try.
func TestReviewAMessageCutAtTheGateStillArrives(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	m := onMachine(f, similar, "karmax")
	inner := f.box
	c := &cutMachine{machine: m, cuts: 1}
	f.box = func(name string) Box {
		if name != "karmax" {
			return inner(name)
		}
		return machineBox{inner(name).(machineBox).box, &agent.Agent{Name: name, C: target.Container{Exec: []string{"docker"}, Name: name, Runner: c}}}
	}
	ctx, at := context.Background(), t0
	err := f.send(ctx, fleetdAgent, "karmax", "the report", "", at)
	for range 5 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	if got := m.landed("the report"); len(got) != 1 {
		t.Errorf("it arrived %d times; send said: %v", len(got), err)
	}
}

// Held by an older fleetd, with no reason and no question: all of them go out, each once, in their order, and new ones behind them.
func TestReviewOldHeldRowsGoFirst(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	m := onMachine(f, similar)
	for i, text := range []string{"old-1", "old-2"} {
		id, err := f.db.BeginRelay(ledger.Relay{From: fleetdAgent, To: "karmax", Text: text, At: t0.Add(time.Duration(i-10) * time.Hour)})
		if err == nil {
			err = f.db.HoldRelay(id)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	_ = f.send(ctx, fleetdAgent, "karmax", "new-3", "", t0)
	m.set(similar, "karmax", "karmax") // the old session still ends while the new one is there
	f.Tick(ctx, t0.Add(10*time.Minute))
	if n := m.calls(); n != 0 {
		t.Errorf("%d model calls while two have the name", n)
	}
	m.set(similar, "karmax")
	_ = f.send(ctx, fleetdAgent, "karmax", "new-4", "", t0.Add(20*time.Minute))
	f.Tick(ctx, t0.Add(40*time.Minute))
	want := []string{"old-1", "old-2", "new-3", "new-4"}
	if got := m.landed(want...); !slices.Equal(got, want) {
		t.Errorf("landed %q", got)
	}
}
