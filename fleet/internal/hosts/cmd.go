package hosts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// listWait is how long hosts ls waits for the slowest host.
var listWait = 3 * time.Second

// row is a host as hosts ls and hosts check print it with --json.
type row struct {
	Host
	State State  `json:"state"`
	Why   string `json:"why,omitempty"`
	Scope string `json:"scope,omitempty"`
	Now   bool   `json:"current,omitempty"`
}

// Cmd is the command hosts, the same in fleetctl and fleetdesk.
func Cmd(ctx context.Context, args []string, out io.Writer) error {
	use := fmt.Errorf(`usage: %[1]s hosts [ls] [--json]
       %[1]s hosts add <address> [--name N] [--account <user>]      a machine on your tailnet, or this one; <user> runs it, when that is not you or root
       %[1]s hosts add --ssh [user@]host[:port] [--at A] [--name N]  one that ssh reaches; its desk is at A there (127.0.0.1:7878)
       %[1]s hosts rename <host> <name>
       %[1]s hosts rm <host>
       %[1]s hosts check <host> [--json]
       %[1]s hosts lan <host> on|off                                  its local network: on (by itself for an admin device) or off`, Program)
	verb := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("hosts "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var asJSON bool
	var name, ssh, at, account string
	switch verb {
	case "ls", "check":
		fs.BoolVar(&asJSON, "json", false, "")
	case "add":
		fs.StringVar(&name, "name", "", "")
		fs.StringVar(&ssh, "ssh", "", "")
		fs.StringVar(&at, "at", "", "")
		fs.StringVar(&account, "account", "", "")
	}
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return use
		}
		if args = fs.Args(); len(args) > 0 {
			pos, args = append(pos, args[0]), args[1:]
		}
	}
	want := map[string]int{"ls": 0, "add": 1, "rename": 2, "rm": 1, "check": 1, "lan": 2}
	n, ok := want[verb]
	if ssh != "" {
		n = 0
	}
	if !ok || len(pos) != n || at != "" && ssh == "" {
		return use
	}
	b, err := Open("")
	if err != nil {
		return err
	}
	if verb == "ls" {
		return b.printAll(ctx, out, asJSON)
	}
	if verb == "add" {
		h := Host{Name: name, SSH: ssh, URL: at}
		if ssh == "" {
			h.URL = pos[0]
		}
		if account != "" {
			uid, err := accountOf(account)
			if err != nil {
				return err
			}
			h.Account = uid
		}
		before := map[string]bool{}
		for _, o := range b.List() {
			before[o.ID] = true
		}
		st, err := b.Add(ctx, h)
		if err != nil {
			return fmt.Errorf("not saved: %w", err)
		}
		did := "saved"
		if before[st.ID] {
			did = "saved already, and now up to date"
		}
		fmt.Fprintf(out, "%s: %s (%s), which knows you as %s\n", did, st.Name, where(st.Host), st.Scope)
		if st.Why != "" {
			fmt.Fprintln(out, st.Why)
		}
		return nil
	}
	h, err := b.Find(pos[0])
	if err != nil {
		return err
	}
	switch verb {
	case "rename":
		if err := b.Rename(h.ID, pos[1]); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s is now called %s\n", h.Name, pos[1])
	case "lan":
		if pos[1] != "on" && pos[1] != "off" {
			return use
		}
		if err := b.LAN(ctx, h.ID, pos[1] == "on"); err != nil {
			return err
		}
		if pos[1] == "off" {
			fmt.Fprintf(out, "%s is reached over Tailscale only; the host no longer knows this machine's local network key\n", h.Name)
		} else if g, err := b.saved(h.ID); err == nil && g.LAN.usable() {
			fmt.Fprintf(out, "%s is tried on its local network first (%s), then over Tailscale\n", h.Name, strings.Join(g.LAN.Addrs, ", "))
		} else {
			fmt.Fprintf(out, "%s does not offer its local network to this device: it is reached over Tailscale\n", h.Name)
		}
	case "rm":
		if err := b.Remove(h.ID); err != nil {
			return err
		}
		fmt.Fprintf(out, "forgot %s (%s), its token and its state here; nothing changed on the host\n", h.Name, where(h))
	case "check":
		st := b.Check(ctx, h.ID)
		if asJSON {
			if err := printJSON(out, row{Host: st.Host, State: st.State, Why: st.Why, Scope: st.Scope}); err != nil {
				return err
			}
		} else if st.State == StateUp {
			fmt.Fprintf(out, "%s is up (%s), and knows you as %s\n", st.Name, where(st.Host), st.Scope)
			if st.Way != "" {
				fmt.Fprintf(out, "way: %s\n", st.Way)
			}
			if st.Why != "" {
				fmt.Fprintln(out, st.Why)
			}
		}
		if st.State != StateUp {
			return fmt.Errorf("%s is %s: %s", st.Name, stateWord(st.State), st.Why)
		}
	}
	return nil
}

// where is how h is reached, for a person.
func where(h Host) string {
	switch h.Reach {
	case ReachSSH:
		return "ssh " + h.SSH
	case ReachLocal:
		return h.URL + ", this machine"
	}
	return h.URL
}

func stateWord(s State) string {
	if s == StateNeedsSwitch {
		return "on another tailnet"
	}
	return string(s)
}

// printAll asks every host at once and lists them, one that does not answer in time as off.
func (b *Book) printAll(ctx context.Context, out io.Writer, asJSON bool) error {
	l := b.List()
	rows := make([]row, len(l))
	cur, _ := b.Current()
	ctx, cancel := context.WithTimeout(ctx, listWait)
	defer cancel()
	var wg sync.WaitGroup
	for i, h := range l {
		wg.Go(func() {
			st := b.Check(ctx, h.ID)
			if st.Name == "" { // removed meanwhile
				st.Host = h
			}
			rows[i] = row{Host: st.Host, State: st.State, Why: st.Why, Scope: st.Scope, Now: h.ID == cur.ID}
		})
	}
	wg.Wait()
	if asJSON {
		return printJSON(out, rows)
	}
	if len(rows) == 0 {
		fmt.Fprintf(out, "no hosts saved: %s hosts add <address>\n", Program)
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tSTATE\tWHERE\tSEEN\tWHY")
	for _, r := range rows {
		mark := " "
		if r.Now {
			mark = "*"
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\n", mark, r.Name, stateWord(r.State), where(r.Host), seenAt(r.Seen, time.Now()), cmp.Or(r.Why, "-"))
	}
	return tw.Flush()
}

func seenAt(t, now time.Time) string {
	switch d := now.Sub(t); {
	case t.IsZero():
		return "never"
	case d < -time.Minute: // from a clock that was wrong
		return t.Local().Format("2 Jan 2006 15:04")
	case d < time.Minute:
		return "now"
	case d < 20*time.Hour:
		return t.Local().Format("15:04")
	}
	return t.Local().Format("2 Jan 15:04")
}

func printJSON(out io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return errors.New("the hosts could not be written as JSON")
	}
	_, err = fmt.Fprintln(out, string(b))
	return err
}
