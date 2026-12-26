package fleetctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// serverFile is where connect keeps the fleetd it reached: for a machine
// that is not a fleet host, the one every command talks to.
func serverFile() (string, error) {
	if p := os.Getenv("FLEETCTL_SERVER_FILE"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fleetctl", "server"), nil
}

// savedServer is the fleetd connect saved, "" when none.
func savedServer() string {
	p, err := serverFile()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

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
	c := &client{base: u, timeout: 20 * time.Second}
	var who struct{ Scope, Name, Lent string }
	if err := c.do("GET", "/v1/whoami", nil, &who); err != nil {
		if refused(err) { // not tagged yet: the install that knocks still gets the name
			keepFirstInstall(u)
		}
		return err
	}
	p, err := serverFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	_ = migrateSingleFiles() // before the server they belong to is replaced
	if err := os.WriteFile(p, []byte(u+"\n"), 0o644); err != nil {
		return err
	}
	on := ""
	if st, err := currentTailnet(true); err == nil {
		on = st.Tailnet
		if err := saveFleet(savedFleet{Tailnet: st.Tailnet, URL: u, Host: hostOf(st, u), Reached: time.Now()}); err != nil {
			return err
		}
		saveLast(st.Tailnet)
	} else {
		saveLast("")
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
