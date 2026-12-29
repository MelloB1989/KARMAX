package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// ownName is a host name as a request's Host has it: ASCII, no port, no wildcard.
var ownName = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?)*\.?$`)

func (c *Config) namesValidate() error {
	for _, n := range c.Names {
		if _, err := netip.ParseAddr(n); err == nil {
			return fmt.Errorf("names: %q is an address, which fleetd always answers to: leave it out", n)
		}
		if len(n) > 253 || !ownName.MatchString(n) {
			return fmt.Errorf("names: %q: want a host name alone, e.g. fleet.example.com: no scheme, port, path or wildcard", n)
		}
	}
	return nil
}

// OwnNames is each name fleet.yaml calls fleetd by, lower case, without
// addresses: names, and the hosts of its listeners and of the URLs that lead
// to it.
func (c *Config) OwnNames() []string {
	out := slices.Clone(c.Names)
	listens := []string{c.Listen, c.RelayListen, c.OTLPListen, c.HostFiles.LAN()}
	var urls []string
	if c.Tailnet != nil {
		listens = append(listens, c.Tailnet.Listen)
	}
	if c.Console != nil {
		urls = append(urls, c.Console.FleetdURL)
	}
	if c.Karmax.Asks != nil {
		urls = append(urls, c.Karmax.Asks.CallbackURL)
	}
	for _, h := range c.Hosts {
		urls = append(urls, h.FleetdURL, h.OTLPURL)
		if h.SSH != nil {
			out = append(out, h.SSH.Bind)
		}
	}
	for _, l := range listens {
		if name, _, err := net.SplitHostPort(l); err == nil {
			out = append(out, name)
		}
	}
	for _, s := range urls {
		if u, err := url.Parse(s); err == nil {
			out = append(out, u.Hostname())
		}
	}
	for i, n := range out {
		out[i] = strings.ToLower(strings.TrimSuffix(n, "."))
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(n string) bool {
		_, err := netip.ParseAddr(n)
		return err == nil || n == ""
	})
}
