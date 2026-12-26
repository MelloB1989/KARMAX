package fleetd

import (
	"io/fs"
	"net"
	"os"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

// localAddr says whether a listen address can be bound now: it names no
// address, or one of this host's.
func localAddr(address string, addrs func() ([]net.Addr, error)) (bool, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false, err
	}
	ip := net.ParseIP(host)
	if host == "" || ip == nil || ip.IsUnspecified() {
		return true, nil
	}
	have, err := addrs()
	if err != nil {
		return false, err
	}
	for _, a := range have {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true, nil
		}
	}
	return false, nil
}

// waitSocket returns once path is a unix socket, saying once that it is not yet.
func waitSocket(path string, every time.Duration, logf func(string, ...any)) {
	for logged := false; ; logged = true {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Type() == fs.ModeSocket {
			return
		}
		if !logged {
			logf("tailnet api: no tailscaled socket at %s (for the Tailscale app, set tailnet.socket: app); it listens once there is one", path)
		}
		time.Sleep(every)
	}
}

// waitTailscaled waits for tailscaled's socket; the Tailscale app has none, its LocalAPI is found per request.
func waitTailscaled(socket string, every time.Duration, logf func(string, ...any)) {
	if socket == config.TailscaleApp {
		return
	}
	waitSocket(socket, every, logf)
}

// localAPILine names the LocalAPI the tailnet api asks (where: its socket or the app's address), never its token.
func localAPILine(socket, where string) string {
	switch {
	case socket != config.TailscaleApp:
		return "tailnet api: tailscaled's LocalAPI socket " + socket
	case where == "":
		return "tailnet api: the Tailscale app's LocalAPI, not found yet: looked for on each request"
	}
	return "tailnet api: the Tailscale app's LocalAPI on " + where
}
