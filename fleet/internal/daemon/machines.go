package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

// A temporary build host must be a machine of its own: under a second name, another host's jobs would look like
// strays there. These find the machine behind a docker argv, whatever name or context it goes by.

// dockerEndpoint is where a docker argv reaches: its -H, else its context's endpoint as docker says; [docker] alone is
// what fleetd itself uses.
func dockerEndpoint(ctx context.Context, exec []string) (string, error) {
	if len(exec) == 0 || path.Base(exec[0]) != "docker" {
		return "", errors.New("not a docker command")
	}
	if len(exec) == 3 && exec[1] == "-H" {
		return exec[2], nil
	}
	out, err := run(ctx, append(slices.Clone(exec), "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"), nil)
	return strings.TrimSpace(string(out)), err
}

// sshAddr is the host:port ssh dials for a target ([user@]host[:port]), by its own config; the target's as written
// when ssh does not say.
func sshAddr(ctx context.Context, target string) string {
	host := target[strings.LastIndex(target, "@")+1:]
	args := []string{"ssh", "-G"}
	port := "22"
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port, args = h, p, append(args, "-p", p)
	}
	if out, err := run(ctx, append(args, "--", host), nil); err == nil {
		for line := range strings.Lines(string(out)) {
			switch k, v, _ := strings.Cut(strings.TrimSpace(line), " "); k {
			case "hostname":
				host = v
			case "port":
				port = v
			}
		}
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}

// ownMachine refuses a temporary host that is fleetd's own machine or one that another host has already.
func (f *Fleet) ownMachine(ctx context.Context, h config.BuildHost) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	end, err := f.dockerEndpoint(ctx, h.Exec)
	if err != nil {
		return fmt.Errorf("exec: where it reaches is not known: %v", err)
	}
	target, ssh := strings.CutPrefix(end, "ssh://")
	if !ssh {
		return fmt.Errorf("exec reaches %q: want a machine over ssh, not a socket or an open port", end)
	}
	mine := []string{f.sshAddr(ctx, strings.TrimSuffix(target, "/")), f.sshAddr(ctx, h.SSH)}
	used := func(who string, exec []string, targets ...string) error {
		if len(exec) > 0 && slices.Equal(exec, h.Exec) {
			return fmt.Errorf("it is the machine of %s: its exec is the same", who)
		}
		if len(exec) > 0 {
			// One that docker does not know is not reached by its host either.
			if end, err := f.dockerEndpoint(ctx, exec); err == nil {
				targets = append(targets, end)
			}
		}
		for _, t := range targets {
			t, isSSH := strings.CutPrefix(t, "ssh://")
			if t == "" || !isSSH && strings.Contains(t, "://") {
				continue
			}
			if at := f.sshAddr(ctx, strings.TrimSuffix(t, "/")); slices.Contains(mine, at) {
				return fmt.Errorf("it is the machine of %s: both are %s", who, at)
			}
		}
		return nil
	}
	self, _ := os.Hostname()
	if err := used("fleetd itself", []string{"docker"}, "localhost", "127.0.0.1", "[::1]:22", self, f.cfg.Build.DockerHost); err != nil {
		return err
	}
	for n, b := range f.cfg.BuildHosts {
		if err := used("build host "+n, b.Exec, b.SSH); err != nil {
			return err
		}
	}
	for n, t := range f.temps.all() {
		if err := used("build host "+n, t.Exec, t.SSH); err != nil {
			return err
		}
	}
	for n, a := range f.cfg.Hosts {
		target := ""
		if a.SSH != nil {
			target = a.SSH.Target
		}
		if err := used("agent host "+n, a.Exec, target); err != nil {
			return err
		}
	}
	return nil
}
