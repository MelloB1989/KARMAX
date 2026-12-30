package fleetd

import (
	"context"
	"fmt"
	"net"
	"path/filepath"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/lan"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// localNetFile is where the keys that devices gave in are kept, in the state folder.
const localNetFile = "lan-devices.json"

// localNet is the local network as fleet.yaml's lan.listen has it, nil when
// it is off. An address that may reach a public network, or no tailnet: to
// give a key in, refuses that part with the reason, and the rest of fleetd
// starts as before.
func localNet(cfg *config.Config, ifaces func() ([]net.Addr, error)) (*server.LocalNet, error) {
	if cfg.LAN.Listen == "" {
		return nil, nil
	}
	if cfg.Tailnet == nil {
		return nil, fmt.Errorf("lan.listen needs tailnet: devices give their keys in over Tailscale")
	}
	if err := lan.CheckListen(cfg.LAN.Listen, ifaces); err != nil {
		return nil, err
	}
	key, err := lan.LoadKey(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	store, err := lan.OpenStore(filepath.Join(cfg.StateDir, localNetFile))
	if err != nil {
		return nil, err
	}
	lapi := localAPI(cfg.Tailnet)
	status := func(ctx context.Context) (*tailnet.Status, error) { return lapi.Status(ctx, true) }
	return server.NewLocalNet(cfg.LAN.Listen, key, store, server.TailscaleAsk(status))
}
