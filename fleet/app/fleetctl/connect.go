package fleetctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// connectCmd: connect <url>. Asks that fleetd who you are — on its tailnet
// listener, Tailscale says, no token — and saves it as the fleetd of the
// tailnet this machine is on (and as the one to use without Tailscale up).
func connectCmd(args []string) error {
	const use = "usage: fleetctl connect http://<fleetd host>:7878"
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return errors.New(use)
	}
	u := strings.TrimRight(args[0], "/")
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	c := &hosts.Conn{Base: u, Timeout: 20 * time.Second}
	var who struct{ Scope, Name, Lent string }
	if err := c.Do("GET", "/v1/whoami", nil, &who); err != nil {
		if refused(err) { // not tagged yet: the install that knocks still gets the name
			keepFirstInstall(u)
		}
		return err
	}
	st, terr := hosts.CurrentTailnet(true)
	if terr == nil {
		if err := hosts.Several(st, u); err != nil {
			return err
		}
	}
	p, err := hosts.ServerFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	_ = hosts.MigrateSingleFiles() // before the server they belong to is replaced
	if err := os.WriteFile(p, []byte(u+"\n"), 0o644); err != nil {
		return err
	}
	on := ""
	if terr == nil {
		on = st.Tailnet
		f := hosts.FleetAt(st, u)
		f.Named = true
		if err := hosts.SaveFleet(f); err != nil {
			return err
		}
		hosts.SaveLast(st.Tailnet)
	} else {
		hosts.SaveLast("")
	}
	b, _ := fetchInstall(context.Background(), u) // none: the name of a fleet connected before must not stay
	keepInstall(on, b)
	switch who.Scope {
	case "guest":
		fmt.Printf("connected to %s as %s, a guest: you use the agents lent to this device (%s), and see and close your own tasks\n", u, who.Name, who.Lent)
	case "full":
		fmt.Printf("connected to %s as %s, an admin\n", u, who.Name)
	default:
		fmt.Printf("connected to %s as %s (scope %s)\n", u, who.Name, who.Scope)
	}
	return nil
}
