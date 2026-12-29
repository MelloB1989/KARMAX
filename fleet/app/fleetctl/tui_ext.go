package fleetctl

import (
	"context"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// tuiExts is tui.ExtClient: the extensions of the fleet that is followed.
type tuiExts struct{ a *hosts.API }

func (t tuiExts) Extensions(ctx context.Context) ([]fleetapi.Extension, error) {
	var l fleetapi.Extensions
	err := t.a.Do(ctx, "GET", fleetapi.PathExtensions, nil, &l, hosts.CallTimeout)
	return l.Extensions, err
}

func (t tuiExts) Install() string {
	c := t.a.Cur()
	if c.Base == "" || c.Tailnet == "" && hosts.OnFleetdsMachine(c.Base) { // loopback serves no builds
		return ""
	}
	return "curl -fsSL " + c.Base + "/install.sh | sh"
}

func (t tuiExts) Transport(extension string) screen.Transport {
	return hosts.ExtTransport{A: t.a, Prefix: ext.Prefix + extension + "/"}
}
