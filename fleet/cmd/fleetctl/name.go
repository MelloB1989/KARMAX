package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// installYAML is what fleetd serves at /install.yaml, kept under that name
// among the fleet's own files.
const installYAML = "install.yaml"

// installFile is where tailnet's fleet's install.yaml is kept; with no
// tailnet, beside serverFile.
func installFile(tailnet string) (string, error) {
	if tailnet == "" {
		dir, err := configDir()
		return filepath.Join(dir, installYAML), err
	}
	return fleetFile(tailnet, installYAML)
}

// fetchInstall is the install.yaml of the fleetd at base. No token goes with
// the request: the route is open to any person on the tailnet.
func fetchInstall(base string) ([]byte, error) {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: tr}).Get(base + "/" + installYAML)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", installYAML, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<10))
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
		_ = writeWhole(p, b, 0o600)
	}
}

// keepFirstInstall keeps the install.yaml of a fleetd that refused this
// device, unless a fleet is saved here already: that one keeps its name.
func keepFirstInstall(base string) {
	on := ""
	if st, err := currentTailnet(false); err == nil {
		on = st.Tailnet
	}
	if _, saved := fleetOn(on); saved || on == "" && savedServer() != "" {
		return
	}
	if b, err := fetchInstall(base); err == nil {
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
	var f struct {
		Client custom.Client `yaml:"client"`
	}
	if yaml.Unmarshal(b, &f) != nil {
		return custom.DefaultName
	}
	if n := custom.CleanName(f.Client.Name); n != "" {
		return n
	}
	return custom.DefaultName
}
