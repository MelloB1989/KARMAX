package daemon

import (
	"context"
	"strings"
	"testing"
)

func (b machineBox) Reachable(ctx context.Context, name string) error {
	return b.a.Reachable(ctx, name)
}

func TestAnOrchestratorNameNoSessionHasIsAlertedOncePerAbsence(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	m := onMachine(f, "karmax")
	at := t0
	ticks := func(n int) {
		for range n {
			at = at.Add(orchestratorEvery)
			f.Tick(context.Background(), at)
		}
	}
	ticks(2)
	m.set(similar)
	ticks(1) // it may be restarting
	if len(out.alerts) != 0 {
		t.Fatalf("alerts = %q", out.alerts)
	}
	ticks(5)
	if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], `orchestrator.name is "karmax"`) || !strings.Contains(out.alerts[0], "no session has this name") {
		t.Fatalf("alerts = %q", out.alerts)
	}
	m.set("karmax", similar)
	ticks(1)
	m.set("karmax", "karmax")
	ticks(3)
	if len(out.alerts) != 2 || !strings.Contains(out.alerts[1], "more than one session has this name") {
		t.Fatalf("alerts = %q", out.alerts)
	}
	if n := m.calls(); n != 0 {
		t.Fatalf("%d model calls", n)
	}
}
