package fleetctl

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// installYAML is what fleetd serves at /install.yaml, kept under that name
// among the fleet's own files.
const installYAML = "install.yaml"

// installFile is where tailnet's fleet's install.yaml is kept; with no
// tailnet, beside hosts.ServerFile.
func installFile(tailnet string) (string, error) {
	if tailnet == "" {
		dir, err := hosts.ConfigDir()
		return filepath.Join(dir, installYAML), err
	}
	return hosts.FleetFile(tailnet, installYAML)
}

// fetchInstall is the install.yaml of the fleetd at base. No token goes with
// the request: the route is open to any person on the tailnet. One that does
// not parse is an error.
func fetchInstall(ctx context.Context, base string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+installYAML, nil)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, DisableKeepAlives: true}
	resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", installYAML, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	_, err = clientPart(b)
	return b, err
}

// keepInstall keeps b as tailnet's fleet's install.yaml; empty removes it.
// It costs only the name, so it never fails a connect.
func keepInstall(tailnet string, b []byte) {
	p, err := installFile(tailnet)
	if err != nil {
		return
	}
	if len(b) == 0 {
		_ = os.Remove(p)
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o700) == nil {
		_ = hosts.WriteWhole(p, b, 0o600)
	}
}

// keepFirstInstall keeps the install.yaml of a fleetd that refused this
// device, unless a fleet is saved here already: that one keeps its name.
func keepFirstInstall(base string) {
	on := ""
	if st, err := hosts.CurrentTailnet(false); err == nil {
		on = st.Tailnet
	}
	if _, saved := hosts.FleetOn(on); saved || on == "" && hosts.SavedServer() != "" {
		return
	}
	if b, err := fetchInstall(context.Background(), base); err == nil {
		keepInstall(on, b)
	}
}

// fleetName is the name tailnet's fleet goes by, from the file connect kept:
// no network. Absent or broken, it is the default.
func fleetName(tailnet string) string {
	p, err := installFile(tailnet)
	if err != nil {
		return custom.DefaultName
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return custom.DefaultName
	}
	part, err := clientPart(b)
	if err != nil {
		return custom.DefaultName
	}
	return nameOr(part)
}

// clientPart is the client: part of an install.yaml; a key it does not know
// is a newer fleet's, and ignored.
func clientPart(b []byte) (custom.Client, error) {
	var f struct {
		Client custom.Client `yaml:"client"`
	}
	err := yaml.Unmarshal(b, &f)
	return f.Client, err
}

// nameOr is c's name as it may be shown, else the default.
func nameOr(c custom.Client) string {
	if n := custom.CleanName(c.Name); n != "" {
		return n
	}
	return custom.DefaultName
}

// ownFleetd: c talks to this machine's own fleetd, by the local config.
func ownFleetd(c *hosts.Conn) bool {
	host, err := hosts.HasFleetYAML()
	return err == nil && host && c.Tailnet == "" && hosts.OnFleetdsMachine(c.Base)
}

// shownName is the name of the fleet c talks to, from this machine's files
// alone: on fleetd's own host customize.yaml, elsewhere what was kept.
func shownName(c *hosts.Conn) string {
	if !ownFleetd(c) {
		return fleetName(c.Tailnet)
	}
	// Its client part alone: the rest is fleetd's to judge, which may have
	// extensions that this fleetctl does not know.
	b, err := os.ReadFile(filepath.Join(filepath.Dir(hosts.ConfigPath()), custom.File))
	if err != nil {
		return custom.DefaultName
	}
	part, err := clientPart(b)
	if err != nil {
		return custom.DefaultName
	}
	return nameOr(part)
}

// refreshName fetches the install.yaml of the fleet c talks to, keeps it, and
// is the name then. An empty answer removes the kept one; a failure keeps it.
// A fleetd that connect did not save (FLEETD_URL) has no file to keep.
func refreshName(ctx context.Context, c *hosts.Conn) string {
	if !ownFleetd(c) && (c.Tailnet != "" || c.Base == hosts.SavedServer()) {
		if b, err := fetchInstall(ctx, c.Base); err == nil {
			keepInstall(c.Tailnet, b)
		}
	}
	return shownName(c)
}
