package fleetctl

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
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// operatorTokenEnv and operatorTokenFile hold the operator's own token on the
// host: the only token that decides a project's gates.
const operatorTokenEnv = "FLEET_OPERATOR_TOKEN"

func operatorTokenFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax", "fleet", "operator.token")
}

// operatorToken is the operator's token from the environment, else from its
// file, which must be 0600; "" when there is neither. Set empty (a lead's
// desk) it is none: the file is not read.
func operatorToken() (string, error) {
	if t, ok := os.LookupEnv(operatorTokenEnv); ok {
		return strings.TrimSpace(t), nil
	}
	return readOperatorToken(operatorTokenFile())
}

func readOperatorToken(file string) (string, error) {
	fi, err := os.Stat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("operator token: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("operator token %s: not a regular file", file)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("operator token %s is mode %04o: others may read it; chmod 600 it first", file, perm)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("operator token: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// operatorTokenTailnetEnv names the tailnet whose fleet FLEET_OPERATOR_TOKEN is for.
const operatorTokenTailnetEnv = "FLEET_OPERATOR_TOKEN_TAILNET"

// hasFleetYAML: this machine runs a fleet; an error when it cannot tell.
func hasFleetYAML() (bool, error) {
	_, err := os.Stat(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// fleetHost is why this machine is a fleet host, "" when it is not; one that cannot tell is one.
func fleetHost() string {
	if os.Getenv("FLEETD_URL") != "" {
		return "FLEETD_URL is set"
	}
	yes, err := hasFleetYAML()
	switch {
	case yes:
		return "fleet.yaml at " + configPath()
	case err != nil:
		return "fleetctl cannot tell whether it has a fleet.yaml: " + err.Error()
	}
	return ""
}

// localIP: ip is one of this machine's (tests replace it).
var localIP = func(ip netip.Addr) bool {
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

// urlIsHere: base's host is this machine, self on its tailnet; lookup asks DNS too.
func urlIsHere(base string, self tailnet.Peer, lookup bool) bool {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return false
	}
	h := u.Hostname()
	if ip, err := netip.ParseAddr(h); err == nil {
		return localIP(ip) || self.Has(h)
	}
	if self.Has(h) || strings.EqualFold(h, "localhost") {
		return true
	}
	if !lookup {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
	return slices.ContainsFunc(ips, localIP)
}

// tokenNote says why a token was not sent; each reason once.
var (
	tokenNote  = func(s string) { fmt.Fprintln(os.Stderr, "fleetctl: "+s) }
	tokenNoted sync.Map
)

func noteToken(s string) {
	if _, said := tokenNoted.LoadOrStore(s, true); !said {
		tokenNote(s)
	}
}

// fleetOperatorToken is the operator's token for c's fleet, never another's:
// "" when this machine holds none, or tailscaled does not say it is on the
// token's tailnet now. An error means c's address may be another fleet's.
func (c *client) fleetOperatorToken() (string, error) {
	env, set := os.LookupEnv(operatorTokenEnv)
	if env = strings.TrimSpace(env); set && env == "" {
		return "", nil
	}
	names := strings.TrimSpace(os.Getenv(operatorTokenTailnetEnv))
	if c.tailnet == "" && (names == "" || env == "") { // FLEETD_URL's, a fleet host's, or a saved server on no known tailnet
		yaml, _ := hasFleetYAML()
		given := os.Getenv("FLEETD_URL") != ""
		switch {
		case env != "" && (given || yaml):
			return env, nil
		case env != "":
			noteToken(operatorTokenEnv + " is not sent: Tailscale does not say which tailnet this is")
		case yaml && (!given || urlIsHere(c.base, tailnet.Peer{}, false)):
			return readOperatorToken(operatorTokenFile())
		}
		return "", nil
	}

	st, err := currentTailnet(false)
	if err == nil && c.tailnet != "" && st.Tailnet != c.tailnet {
		return "", fmt.Errorf("Tailscale is on tailnet %s now, not %s: nothing was sent", st.Tailnet, c.tailnet)
	}
	tok := ""
	if c.tailnet != "" {
		p, perr := fleetFile(c.tailnet, tokenFile)
		if perr != nil {
			return "", perr
		}
		if tok, perr = readOperatorToken(p); perr != nil {
			return "", perr
		}
	}
	if err != nil {
		if tok != "" || env != "" {
			noteToken(fmt.Sprintf("the operator's token is not sent: Tailscale does not say which tailnet this is (%v)", err))
		}
		return "", nil
	}
	switch {
	case env == "":
	case names == "":
		noteToken(fmt.Sprintf("%s is not sent: it does not say which fleet it is for; set %s=<its tailnet> (this one is %s)", operatorTokenEnv, operatorTokenTailnetEnv, st.Tailnet))
	case !strings.EqualFold(names, st.Tailnet):
		noteToken(fmt.Sprintf("%s is not sent: it is for tailnet %s, and this is %s", operatorTokenEnv, names, st.Tailnet))
	default:
		return env, nil
	}
	return tok, nil
}

// asOperator is c with the operator's token, when this machine holds it, for
// the calls that decide approvals; c itself otherwise.
func (c *client) asOperator() (*client, error) {
	t, err := c.fleetOperatorToken()
	if err != nil || t == "" {
		return c, err
	}
	o := *c
	o.token = t
	return &o, nil
}
