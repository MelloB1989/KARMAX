package render

import (
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

// Over fleetd's own ssh link the relay and the telemetry end on the host's own
// bridge: a sandbox's packets to them pass INPUT there, never FORWARD.
func TestALinkedHostsRelayIsOnTheHostItself(t *testing.T) {
	h := config.Host{HostLink: config.HostLink{Link: "ssh"}, FleetdURL: "http://172.17.0.1:7879", OTLPURL: "http://172.17.0.1:4318"}
	h.SSH = &config.HostSSH{Bind: "172.17.0.1"}
	in, fwd, err := fleetdPorts(&config.Config{Hosts: map[string]config.Host{"runner-1": h}}, "runner-1")
	if want := []port{{Port: "7879", What: "relay"}, {Port: "4318", What: "telemetry"}}; err != nil || !slices.Equal(in, want) || len(fwd) > 0 {
		t.Errorf("input %+v, forward %+v, %v", in, fwd, err)
	}
	h.Link = ""
	if in, fwd, _ := fleetdPorts(&config.Config{Hosts: map[string]config.Host{"runner-1": h}}, "runner-1"); len(in) > 0 || len(fwd) != 2 {
		t.Errorf("without the link it is another machine: input %+v, forward %+v", in, fwd)
	}
}
