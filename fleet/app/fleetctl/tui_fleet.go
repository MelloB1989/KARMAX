package fleetctl

import (
	"context"
	"errors"
	"fmt"
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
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

func (t tuiFleets) Held() (string, <-chan struct{}) { return t.f.Held() }

func (t tuiFleets) Follow(ctx context.Context, tn string) { t.f.Follow(ctx, tn, false) }

func (t tuiFleets) Alone() bool { return t.f.Alone() }

func (t tuiFleets) List() []tui.FleetChoice {
	all := hosts.LoadFleets()
	held, _ := t.f.Held()
	var out []tui.FleetChoice
	if held != "" && !slices.ContainsFunc(all, func(f hosts.Fleet) bool { return f.Tailnet == held }) {
		out = append(out, tui.FleetChoice{Tailnet: held})
	}
	if hosts.FleetHost() != "" || hosts.RunsHere(all, tailnet.Peer{}, false) != "" {
		return out
	}
	on := t.f.Client().Tailnet
	for _, f := range all {
		out = append(out, tui.FleetChoice{Tailnet: f.Tailnet, Label: f.Label, Host: f.Host, Reached: f.Reached, Current: f.Tailnet == on})
	}
	return out
}

func (t tuiFleets) Switch(ctx context.Context, tn string) error {
	if held, _ := t.f.Held(); held == tn { // Tailscale is there already
		t.f.Follow(ctx, tn, true)
		if c := t.f.Client(); c.Tailnet == tn {
			return nil
		}
		return fmt.Errorf("Tailscale does not say that this machine is on tailnet %s any more", tn)
	}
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
	}, func() { t.f.Leave(tn) })
	return err
}

// attach is AttachCommand on the fleet on the screen as the key is pressed.
// Should this machine be on another tailnet by then, it is refused.
func (t tuiFleets) attach(worker string, mode fleetapi.TermMode) tea.ExecCommand {
	c := *t.f.Client()
	return attachOn(func() (*hosts.Conn, error) {
		if c.Base == "" {
			return nil, errors.New("no fleetd for this device on tailnet " + c.Tailnet)
		}
		if on := hosts.OnNow(context.Background(), t.f.TS); on != "" && on != c.Tailnet {
			return nil, fmt.Errorf("%s is on tailnet %s, and this machine is on %s now", worker, c.Tailnet, on)
		}
		return &c, nil
	})(worker, mode)
}
