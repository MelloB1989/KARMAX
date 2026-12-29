package fleetctl

import (
	"context"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// tuiFleets is tui.Fleets over the follower: it asks Tailscale to switch, and only the follower moves.
type tuiFleets struct{ f *hosts.Follower }

func (t tuiFleets) Changed() <-chan struct{} {
	_, gen := t.f.Current()
	return gen
}

func (t tuiFleets) State() (desk, files string) { return hosts.StatePaths(t.f.Client().Tailnet) }

func (t tuiFleets) List() []tui.FleetChoice {
	all := hosts.LoadFleets()
	if hosts.FleetHost() != "" || hosts.RunsHere(all, tailnet.Peer{}, false) != "" {
		return nil
	}
	on := t.f.Client().Tailnet
	var out []tui.FleetChoice
	for _, f := range all {
		out = append(out, tui.FleetChoice{Tailnet: f.Tailnet, Label: f.Label, Host: f.Host, Reached: f.Reached, Current: f.Tailnet == on})
	}
	return out
}

func (t tuiFleets) Switch(ctx context.Context, tn string) error {
	all := hosts.LoadFleets()
	if err := hosts.SwitchRefusal(all); err != nil {
		return err
	}
	to, err := hosts.FindFleet(all, tn)
	if err != nil {
		return err
	}
	defer t.f.Resume(ctx)
	_, err = hosts.SwitchFleet(ctx, t.f.TS, to, func(ctx context.Context) (string, string) {
		on, c := hosts.OnNow(ctx, t.f.TS), t.f.Client()
		if c.Tailnet != on {
			return on, "" // the follower is not there yet
		}
		return on, c.Base
	}, t.f.Pause)
	return err
}
