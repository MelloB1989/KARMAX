package fleetctl

import (
	"fmt"
	"os"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// fleetOperatorToken is the operator's token for c's fleet, never another's:
// "" when this machine holds none, or tailscaled does not say it is on the
// token's tailnet now. An error means c's address may be another fleet's.
func (c *client) fleetOperatorToken() (string, error) {
	env, set := os.LookupEnv(hosts.OperatorTokenEnv)
	if env = strings.TrimSpace(env); set && env == "" {
		return "", nil
	}
	names := strings.TrimSpace(os.Getenv(hosts.OperatorTokenTailnetEnv))
	if c.tailnet == "" && (names == "" || env == "") { // FLEETD_URL's, a fleet host's, or a saved server on no known tailnet
		yaml, _ := hosts.HasFleetYAML()
		given := os.Getenv("FLEETD_URL") != ""
		switch {
		case env != "" && (given || yaml):
			return env, nil
		case env != "":
			hosts.NoteToken(hosts.OperatorTokenEnv + " is not sent: Tailscale does not say which tailnet this is")
		case yaml && (!given || hosts.URLIsHere(c.base, tailnet.Peer{}, false)):
			return hosts.ReadOperatorToken(hosts.OperatorTokenFile())
		}
		return "", nil
	}

	st, err := hosts.CurrentTailnet(false)
	if err == nil && c.tailnet != "" && st.Tailnet != c.tailnet {
		return "", fmt.Errorf("Tailscale is on tailnet %s now, not %s: nothing was sent", st.Tailnet, c.tailnet)
	}
	tok := ""
	if c.tailnet != "" {
		p, perr := hosts.FleetFile(c.tailnet, hosts.TokenFile)
		if perr != nil {
			return "", perr
		}
		if tok, perr = hosts.ReadOperatorToken(p); perr != nil {
			return "", perr
		}
	}
	if err != nil {
		if tok != "" || env != "" {
			hosts.NoteToken(fmt.Sprintf("the operator's token is not sent: Tailscale does not say which tailnet this is (%v)", err))
		}
		return "", nil
	}
	switch {
	case env == "":
	case names == "":
		hosts.NoteToken(fmt.Sprintf("%s is not sent: it does not say which fleet it is for; set %s=<its tailnet> (this one is %s)", hosts.OperatorTokenEnv, hosts.OperatorTokenTailnetEnv, st.Tailnet))
	case !strings.EqualFold(names, st.Tailnet):
		hosts.NoteToken(fmt.Sprintf("%s is not sent: it is for tailnet %s, and this is %s", hosts.OperatorTokenEnv, names, st.Tailnet))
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
