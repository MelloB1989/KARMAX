package fleetctl

import (
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// tailnetFleet sets c to the fleetd of the tailnet this machine is on; with
// no Tailscale up, the last one used, else the one connect saved.
func (c *client) tailnetFleet() error {
	st, err := hosts.CurrentTailnet(false)
	if err != nil {
		if f, ok := hosts.LastFleet(); ok {
			c.base, c.tailnet, c.host, c.reached = f.URL, f.Tailnet, f.Host, f.Reached
			return nil
		}
		c.base = hosts.SavedServer()
		if c.base == "" {
			return fmt.Errorf("no fleetd to talk to: run fleetctl connect http://<fleetd host>:7878 (it is on your tailnet), or set FLEETD_URL")
		}
		if f, ok := hosts.FleetWithURL(c.base); ok {
			c.tailnet, c.host = f.Tailnet, f.Host
		}
		return nil
	}
	f, err := hosts.FleetFor(st, os.Stderr, true)
	if err != nil {
		return err
	}
	_ = hosts.MigrateSingleFiles()
	hosts.SaveLast(f.Tailnet)
	c.base, c.tailnet, c.host, c.reached = f.URL, f.Tailnet, f.Host, f.Reached
	return nil
}

// moved: the tailnet's saved fleetd did not answer at all, so look for it
// again, once; true when another one was found and c now points at it.
func (c *client) moved(err error) bool {
	var op *net.OpError
	if c.tailnet == "" || c.looked || !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	c.looked = true
	st, serr := hosts.CurrentTailnet(true)
	if serr != nil || st.Tailnet != c.tailnet {
		return false
	}
	f, derr := hosts.DiscoverFleet(st, os.Stderr, hosts.Fleet{URL: c.base, Host: c.host}, true)
	if derr != nil {
		return false
	}
	c.base, c.host, c.reached = f.URL, f.Host, f.Reached
	return true
}

// reachedNow records that the tailnet's fleetd answered, at most once a minute.
func (c *client) reachedNow() {
	if c.tailnet == "" || time.Since(c.reached) < time.Minute {
		return
	}
	c.reached = time.Now()
	hosts.TouchFleet(c.tailnet, c.reached)
}
