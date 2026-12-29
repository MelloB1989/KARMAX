//go:build unix

package fleetdesk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/deskhost"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// serve is deskhost.Run; the tests' own.
var serve = deskhost.Run

func hostCmd(ctx context.Context, args []string, out, errOut io.Writer) error {
	dir, err := deskhost.DefaultDir()
	if err != nil {
		return err
	}
	word := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		word, args = args[0], args[1:]
	}
	switch word {
	case "", "install":
		fl := flag.NewFlagSet("fleetdesk host", flag.ContinueOnError)
		fl.SetOutput(errOut)
		port := fl.Int("port", deskhost.DefaultPort, "the port, on loopback and on the tailnet")
		noRule := fl.Bool("no-owner-rule", false, "allow each device by name, your own too")
		if err := fl.Parse(args); err != nil {
			return err
		}
		if fl.NArg() > 0 {
			return fmt.Errorf("host: %q is not understood (fleetdesk help)", fl.Arg(0))
		}
		if *port < 1 || *port > 65535 {
			return fmt.Errorf("host: --port %d: want 1 to 65535", *port)
		}
		if word == "install" {
			return installHost(ctx, *port, *noRule, out)
		}
		l := log.New(errOut, "", log.LstdFlags)
		return serve(ctx, deskhost.Options{Dir: dir, Port: *port, NoOwnerRule: *noRule, Tailscale: tailscale(), Log: l.Printf})
	case "ls":
		if len(args) > 0 {
			return errors.New("host ls takes nothing more")
		}
		var l fleetapi.AccessList
		if err := ask(ctx, dir, http.MethodGet, nil, &l); err != nil {
			return err
		}
		return printAccess(out, l)
	case "allow", "deny", "forget":
		yes := slices.Contains(args, "--yes")
		args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--yes" })
		if len(args) != 1 || strings.HasPrefix(args[0], "-") {
			return fmt.Errorf("host %s: want one device: its name on the tailnet, or its id", word)
		}
		if word == "allow" && !yes {
			return fmt.Errorf("host allow: whoever uses %s can then do everything on this machine that you can: read your files, run commands, write to your sessions. If you want that: fleetdesk host allow %s --yes", args[0], args[0])
		}
		op := map[string]string{"allow": fleetapi.AccessAdmin, "deny": deskhost.OpDeny, "forget": fleetapi.AccessRevoke}[word]
		var l fleetapi.AccessList
		if err := ask(ctx, dir, http.MethodPost, fleetapi.AccessChange{Op: op, Device: args[0]}, &l); err != nil {
			return err
		}
		return printAccess(out, l)
	}
	return fmt.Errorf("host: no command %q (fleetdesk help)", word)
}

// tailscale is this machine's tailscaled, nil when there is no Tailscale. It
// may come up later than the host does: at a boot it does.
func tailscale() deskhost.Tailscale {
	for _, s := range []string{"/var/run/tailscale/tailscaled.sock", "/var/run/tailscaled.socket"} {
		if fi, err := os.Stat(s); err == nil && fi.Mode().Type() == fs.ModeSocket {
			return &tailnet.Local{Socket: s}
		}
	}
	if _, err := tailnet.FindCLI(); err != nil {
		return nil
	}
	if runtime.GOOS == "darwin" {
		return tailnet.MacApp()
	}
	return &tailnet.Local{Socket: "/var/run/tailscale/tailscaled.sock"}
}

var errNotRunning = errors.New("the host does not run, so no device gets in: start it with fleetdesk host")

// ask is a request to the host that runs on this machine, for its devices.
func ask(ctx context.Context, dir, method string, in, out any) error {
	tok, err := deskhost.Token(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("no host ran here yet: start it with fleetdesk host")
	}
	if err != nil {
		return err
	}
	if !deskhost.Running(dir) {
		return errNotRunning
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+deskhost.Address(dir)+fleetapi.PathAccess, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	// No proxy: the token goes to this machine and nowhere else.
	c := &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if errors.Is(err, syscall.ECONNREFUSED) {
		return errNotRunning
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if b, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20)); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		_ = json.Unmarshal(b, &e)
		return errors.New(cmp.Or(e.Error, resp.Status))
	}
	return json.Unmarshal(b, out)
}

func printAccess(out io.Writer, l fleetapi.AccessList) error {
	if len(l.Devices)+len(l.Knocks) == 0 {
		_, err := fmt.Fprintln(out, "no device has asked yet. Yours are let in when they are signed in to Tailscale as this machine is")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, d := range l.Devices {
		is := "allowed"
		switch {
		case d.Role == deskhost.RoleDenied:
			is = "denied"
		case d.TaggedBy == deskhost.ByOwner:
			is = "yours"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", is, clean(d.Name), clean(cmp.Or(d.Login, "-")), clean(d.StableID))
	}
	for _, k := range l.Knocks {
		fmt.Fprintf(w, "asked\t%s\t%s\t%s\n", clean(k.Name), clean(k.Login), clean(k.StableID))
	}
	return w.Flush()
}

// clean is another machine's word as a terminal may show it.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return '?'
		}
		return r
	}, s)
}
