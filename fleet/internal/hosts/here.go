package hosts

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// RunsHere is which saved fleet's fleetd is on this machine, "" for none.
func RunsHere(all []Fleet, self tailnet.Peer, lookup bool) string {
	for _, f := range all {
		if URLIsHere(f.URL, self, lookup) {
			return "tailnet " + f.Tailnet + "'s fleetd, " + f.URL
		}
	}
	return ""
}

func refusedHere(why string) error {
	return fmt.Errorf("this machine is a fleet host (%s): switching its Tailscale account would cut fleetd off from its agents and users; switch on the machine you work from", why)
}

// SwitchRefusal is why this machine may not switch fleets; nil when it may.
func SwitchRefusal(all []Fleet) error {
	if why := FleetHost(); why != "" {
		return refusedHere(why)
	}
	var self tailnet.Peer
	if st, err := CurrentTailnet(false); err == nil {
		self = st.Self
	}
	if why := RunsHere(all, self, true); why != "" {
		return refusedHere(why)
	}
	switch len(all) {
	case 0:
		return errors.New("no fleets saved: fleetctl connect http://<fleetd host>:7878 saves one")
	case 1:
		return fmt.Errorf("only one fleet is saved (%s): nothing to switch to; on the other tailnet, fleetctl connect http://<fleetd host>:7878 saves it", all[0].Tailnet)
	}
	return nil
}

func ConfigPath() string {
	if p := os.Getenv("FLEET_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax", "fleet", "fleet.yaml")
}

// HasFleetYAML: this machine runs a fleet; an error when it cannot tell.
func HasFleetYAML() (bool, error) {
	_, err := os.Stat(ConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// FleetHost is why this machine is a fleet host, "" when it is not; one that cannot tell is one.
func FleetHost() string {
	if os.Getenv("FLEETD_URL") != "" {
		return "FLEETD_URL is set"
	}
	yes, err := HasFleetYAML()
	switch {
	case yes:
		return "fleet.yaml at " + ConfigPath()
	case err != nil:
		return "fleetctl cannot tell whether it has a fleet.yaml: " + err.Error()
	}
	return ""
}

// LocalIP: ip is one of this machine's (tests replace it).
var LocalIP = func(ip netip.Addr) bool {
	if ip = ip.Unmap(); ip.IsLoopback() {
		return true
	}
	as, err := net.InterfaceAddrs()
	if err != nil {
		return true // it cannot tell
	}
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Unmap() == ip {
			return true
		}
	}
	return false
}

// URLIsHere: base's host is this machine, self on its tailnet; lookup asks DNS too.
func URLIsHere(base string, self tailnet.Peer, lookup bool) bool {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return false
	}
	h := u.Hostname()
	if ip, err := netip.ParseAddr(h); err == nil {
		return LocalIP(ip) || self.Has(h)
	}
	dns := strings.ToLower(self.DNSName)
	short, _, _ := strings.Cut(dns, ".")
	if n := strings.TrimSuffix(strings.ToLower(h), "."); n == "localhost" || n != "" && (n == dns || n == short) {
		return true
	}
	if !lookup {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
	return slices.ContainsFunc(ips, LocalIP)
}

// OnFleetdsMachine: fleetd runs where fleetctl does (its address is this
// machine's, or this is a fleet host reaching its own fleetd), so a file
// here is a file there.
func OnFleetdsMachine(base string) bool {
	if u, err := url.Parse(base); err == nil {
		h := u.Hostname()
		if h == "localhost" {
			return true
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	_, err := os.Stat(ConfigPath())
	return err == nil && os.Getenv("FLEETD_URL") == ""
}
