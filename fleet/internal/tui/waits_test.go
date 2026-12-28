package tui

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestAWaitingWorkerSaysWhy(t *testing.T) {
	th := &Theme{}
	for want, w := range map[string]fleetapi.Worker{
		"waiting":  {State: "waiting"}, // an older fleetd
		"asks":     {State: "waiting", Waits: &fleetapi.Waits{Why: fleetapi.WaitAsks}},
		"reported": {State: "waiting", Waits: &fleetapi.Waits{Why: fleetapi.WaitReported}},
		"silent":   {State: "waiting", Waits: &fleetapi.Waits{Why: fleetapi.WaitSilent}},
		"working":  {State: "working", Waits: &fleetapi.Waits{Why: fleetapi.WaitSilent}},
	} {
		if _, got := th.Worker(w); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if _, got := th.Worker(fleetapi.Worker{State: "waiting", Waits: &fleetapi.Waits{Why: "novel"}}); got != "waiting" {
		t.Errorf("an unknown word reads %q", got)
	}
}
