package fleetctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// useFleet is fleets use <fleet>.
func useFleet(q string) error {
	all := hosts.LoadFleets()
	if err := hosts.SwitchRefusal(all); err != nil {
		return err
	}
	to, err := hosts.FindFleet(all, q)
	if err != nil {
		return err
	}
	ts, err := hosts.Tailscaled()
	if err != nil {
		return fmt.Errorf("fleetctl cannot see Tailscale here (%w): pick tailnet %s in the Tailscale app's account menu", err, to.Tailnet)
	}
	if hosts.OnNow(context.Background(), ts) == to.Tailnet {
		if err := hosts.ChooseTailnets(); err != nil {
			return err
		}
		fmt.Printf("already on tailnet %s: fleetd %s\n", to.Tailnet, to.Host)
		return nil
	}
	fmt.Fprintf(os.Stderr, "switching Tailscale to tailnet %s…\n", to.Tailnet)
	who, err := hosts.SwitchFleet(context.Background(), ts, to, hosts.TailscaledAt(ts), nil)
	if err != nil {
		return err
	}
	if err := hosts.ChooseTailnets(); err != nil {
		return err
	}
	as := who.Scope
	if as == "full" {
		as = "admin"
	}
	fmt.Printf("now on tailnet %s: fleetd %s, as %s\n", to.Tailnet, to.Host, as)
	return nil
}

// nameFleet is fleets name <fleet> <label>.
func nameFleet(q, label string) error {
	f, err := hosts.FindFleet(hosts.LoadFleets(), q)
	if err != nil {
		return err
	}
	label = strings.Join(strings.Fields(label), " ")
	if err := hosts.EditFleet(f.Tailnet, func(f *hosts.Fleet) { f.Label = label }); err != nil {
		return err
	}
	if label == "" {
		fmt.Printf("tailnet %s has no name now\n", f.Tailnet)
		return nil
	}
	fmt.Printf("tailnet %s is now called %s\n", f.Tailnet, label)
	return nil
}

// fleetsCmd: fleets [--json] | fleets forget <tailnet> | fleets use <fleet> |
// fleets name <fleet> <label>. Lists the fleet saved for each tailnet, how
// traffic to the current one flows, and marks it.
func fleetsCmd(args []string) error {
	const use = "usage: fleetctl fleets [--json] | fleetctl fleets forget <tailnet> | fleetctl fleets use <fleet> | fleetctl fleets name <fleet> <label>"
	if len(args) > 0 && args[0] == "use" {
		if len(args) != 2 {
			return errors.New(use)
		}
		return useFleet(args[1])
	}
	if len(args) > 0 && args[0] == "name" {
		if len(args) != 3 {
			return errors.New(use)
		}
		return nameFleet(args[1], args[2])
	}
	if len(args) > 0 && args[0] == "forget" {
		if len(args) != 2 {
			return errors.New(use)
		}
		if l, ok := hosts.LastFleet(); ok && l.Tailnet == args[1] {
			hosts.SaveLast("")
		}
		f, ok, err := hosts.ForgetFleet(args[1])
		if err != nil {
			return err
		}
		if ok {
			fmt.Printf("forgot the fleet on %s (%s), its operator token and TUI choices\n", f.Tailnet, f.URL)
			return nil
		}
		return fmt.Errorf("no fleet saved for tailnet %q: fleetctl fleets lists them", args[1])
	}
	var asJSON bool
	_, pos, err := flags("fleets", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") })
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errors.New(use)
	}
	var rows []fleetRow
	st, _ := hosts.CurrentTailnet(true)
	for _, f := range hosts.AllFleets() {
		r := fleetRow{Fleet: f}
		r.Dir, _ = hosts.HostDir(f.ID)
		if st != nil && st.Tailnet == f.Tailnet {
			r.Current, r.Path = true, hosts.PathTo(st, f.URL, f.Host)
			r.Why = hosts.Lost(st, f)
		}
		rows = append(rows, r)
	}
	if asJSON {
		if rows == nil {
			rows = []fleetRow{}
		}
		return printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Println("no fleets saved: a command finds the fleetd on your tailnet, or run fleetctl connect http://<fleetd host>:7878")
		return nil
	}
	printFleets(os.Stdout, rows, time.Now())
	return nil
}

// fleetRow is a saved fleet as fleets lists it.
type fleetRow struct {
	hosts.Fleet
	Path    string `json:"path,omitempty"`
	Current bool   `json:"current"`
	Why     string `json:"why,omitempty"` // Tailscale knows no device there: what to do
	Dir     string `json:"dir"`           // its own files: operator.token, the TUI's choices
}

func printFleets(w io.Writer, rows []fleetRow, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  TAILNET\tNAME\tHOST\tURL\tPATH\tREACHED")
	for _, r := range rows {
		mark, path, name := " ", r.Path, r.Label
		if name == "" {
			name = "-"
		}
		if r.Current {
			mark = "*"
		}
		if path == "" {
			path = "-"
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\t%s\n", mark, r.Tailnet, name, r.Host, r.URL, path, seenAgo(r.Reached, now))
	}
	_ = tw.Flush()
	for _, r := range rows {
		if r.Why != "" {
			fmt.Fprintf(w, "%s: %s\n", r.Tailnet, r.Why)
		}
	}
}
