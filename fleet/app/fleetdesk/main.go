//go:build unix

// Package fleetdesk is the desk of Claude Code sessions as a program of its
// own, without a fleet. `fleetdesk host` serves the sessions of the machine
// that it runs on.
package fleetdesk

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/server"
)

const usage = `fleetdesk: your Claude Code sessions, on every machine of yours

  fleetdesk                       the desk: the sessions of all your hosts
  fleetdesk hosts add <address> [--name <n>]
  fleetdesk hosts add --ssh [user@]host[:port] [--name <n>]
        save a host that serves its sessions: on your tailnet, or over ssh
  fleetdesk hosts [ls]            the saved hosts, and whether each is up
  fleetdesk hosts rename <host> <name> | rm <host> | check <host>

  fleetdesk host [--port <n>] [--no-owner-rule]
        serve this machine's sessions: on loopback, and on your tailnet when
        Tailscale runs. Devices signed in to Tailscale as you are let in;
        with --no-owner-rule each one is allowed by name.
  fleetdesk host install [--port <n>] [--no-owner-rule]
        have this machine run it from now on, also after a restart
  fleetdesk host ls               who may use this desk, and who asked to
  fleetdesk host allow <device>   let a device in: it can do all that you can here
  fleetdesk host deny <device>    shut a device out, one of your own too
  fleetdesk host forget <device>  take back an allow or a deny
  fleetdesk version
`

// Main runs the command line and exits.
func Main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	hosts.Program = "fleetdesk"
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "fleetdesk:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		if !onTerminal() {
			fmt.Fprint(out, usage)
			return nil
		}
		return desk(ctx)
	}
	switch args[0] {
	case "hosts":
		return hosts.Cmd(ctx, args[1:], out)
	case "host":
		return hostCmd(ctx, args[1:], out, errOut)
	case "version", "--version":
		fmt.Fprintln(out, server.Version)
		return nil
	case "help", "--help", "-h":
		fmt.Fprint(out, usage)
		return nil
	}
	return fmt.Errorf("no command %q: want %s (fleetdesk help)", args[0], strings.Join([]string{"host", "hosts", "version"}, ", "))
}
