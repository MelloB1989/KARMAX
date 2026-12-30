package fleetctl

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

const accessUse = `access [--json] | access admin <device> | access lend <device> <agent>… | access unlend <device> <agent>… | access revoke <device> | access explain <login> [api] | access log [--login L] [-n N] | access check [customize.yaml]`

// lendCaveat is said after every lend: a guest at the keyboard of an agent
// can read the Claude login it runs on.
const lendCaveat = `Whoever types into an agent can read its Claude login. Lend agents whose subscription you are
happy to share, or the guest's own.`

// accessCmd is `access` (GET /v1/access) and its changes (POST /v1/access):
// which devices may use the fleet, as admin or as a guest with lent sandbox
// agents, and which have asked.
func accessCmd(args []string) error {
	var asJSON bool
	var login string
	var n int
	_, pos, err := flags("access", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "")
		fs.StringVar(&login, "login", "", "")
		fs.IntVar(&n, "n", 0, "")
	})
	if err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		switch pos[0] {
		case "explain":
			return accessExplain(c, pos[1:], asJSON)
		case "log":
			return accessLog(c, login, n, asJSON)
		case "check":
			return accessCheck(c, pos[1:])
		}
	}
	var l fleetapi.AccessList
	if len(pos) == 0 {
		if err := c.Do("GET", fleetapi.PathAccess, nil, &l); err != nil {
			return err
		}
	} else {
		ch, err := accessChange(pos)
		if err != nil {
			return err
		}
		if err := c.Do("POST", fleetapi.PathAccess, ch, &l); err != nil {
			return err
		}
	}
	if asJSON {
		return printJSON(l)
	}
	printAccess(os.Stdout, l, time.Now())
	if len(pos) > 0 && pos[0] == fleetapi.AccessLend {
		fmt.Println()
		fmt.Println(lendCaveat)
	}
	return nil
}

// accessChange reads `<op> <device> [<agent>…]`.
func accessChange(pos []string) (fleetapi.AccessChange, error) {
	use := errors.New("usage: fleetctl " + accessUse)
	if len(pos) < 2 {
		return fleetapi.AccessChange{}, use
	}
	ch := fleetapi.AccessChange{Op: pos[0], Device: pos[1], Agents: pos[2:]}
	switch ch.Op {
	case fleetapi.AccessAdmin, fleetapi.AccessRevoke:
		if len(ch.Agents) > 0 {
			return ch, use
		}
	case fleetapi.AccessLend, fleetapi.AccessUnlend:
		if len(ch.Agents) == 0 {
			return ch, use
		}
	default:
		return ch, use
	}
	return ch, nil
}

// printAccess writes the tagged devices, then the knocks.
func printAccess(w io.Writer, l fleetapi.AccessList, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DEVICE\tLOGIN\tROLE\tAGENTS\tSEEN")
	for _, d := range l.Devices {
		agents := strings.Join(d.Agents, ",")
		switch {
		case d.Role == fleetapi.RoleAdmin:
			agents = "all"
		case agents == "":
			agents = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", d.Name, d.Login, d.Role, agents, seenAgo(d.LastSeen, now))
	}
	_ = tw.Flush()
	if len(l.Devices) == 0 {
		fmt.Fprintln(w, "no tagged devices: only fleetd's own machine, with the full token, may use the fleet")
	}
	if len(l.Knocks) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Asked, not tagged (fleetctl access admin <device>, or lend <device> <agent>…; the device in full):")
	tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DEVICE\tLOGIN\tASKED\tLAST")
	for _, k := range l.Knocks {
		fmt.Fprintf(tw, "%s\t%s\t%d×\t%s\n", k.Name, k.Login, k.Count, seenAgo(k.Last, now))
	}
	_ = tw.Flush()
}

// seenAgo is how long before now t was, "-" for never.
func seenAgo(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t).Round(time.Minute)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// accessExplain says what somebody may do, and by which line of customize.yaml.
func accessExplain(c *hosts.Conn, pos []string, asJSON bool) error {
	if len(pos) < 1 || len(pos) > 2 {
		return errors.New("usage: fleetctl access explain <login> [api]")
	}
	q := url.Values{"login": {pos[0]}}
	if len(pos) == 2 {
		q.Set("api", pos[1])
	}
	var x fleetapi.AccessExplained
	if err := c.Do("GET", fleetapi.PathAccessExplain+"?"+q.Encode(), nil, &x); err != nil {
		return err
	}
	if asJSON {
		return printJSON(x)
	}
	if x.Warning != "" {
		fmt.Println("WARNING:", x.Warning)
	}
	fmt.Printf("%s is in: %s\n", x.Login, cmp.Or(strings.Join(x.Groups, ", "), "no group"))
	for _, r := range x.Rights {
		fmt.Printf("  may %s by group %s, customize.yaml line %d", r.API, r.Group, r.Line)
		if r.Limits != "" {
			fmt.Printf(" (%s)", r.Limits)
		}
		fmt.Println()
	}
	if len(x.Not) > 0 {
		fmt.Println("  may not:", strings.Join(x.Not, ", "))
	}
	for _, n := range x.Notes {
		fmt.Println("  note:", n)
	}
	return nil
}

// accessLog is who used what with a group's rights.
func accessLog(c *hosts.Conn, login string, n int, asJSON bool) error {
	q := url.Values{}
	if login != "" {
		q.Set("login", login)
	}
	if n > 0 {
		q.Set("n", strconv.Itoa(n))
	}
	var l []fleetapi.AccessUse
	if err := c.Do("GET", fleetapi.PathAccessLog+"?"+q.Encode(), nil, &l); err != nil {
		return err
	}
	if asJSON {
		return printJSON(l)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, u := range l {
		did := "refused"
		if u.Allowed {
			did = "allowed"
		}
		if u.Code == fleetapi.StatusClientClosed {
			did = "caller left" // before the answer, and that is why it ended: no fault of fleetd's
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%s\n", u.At.Local().Format("01-02 15:04:05"), printable(u.Login), did, u.Code, printable(cmp.Or(u.API, "-")), printable(u.Route), printable(u.Path))
	}
	return tw.Flush()
}

// accessCheck asks fleetd what is wrong with a customize.yaml: the one it
// reads, or a file here that is not in place yet.
func accessCheck(c *hosts.Conn, pos []string) error {
	if len(pos) > 1 {
		return errors.New("usage: fleetctl access check [customize.yaml]")
	}
	var x fleetapi.AccessChecked
	var err error
	if len(pos) == 1 {
		b, rerr := os.ReadFile(pos[0])
		if rerr != nil {
			return rerr
		}
		err = c.Do("POST", fleetapi.PathAccessCheck, fleetapi.AccessCheck{Text: string(b)}, &x)
	} else {
		err = c.Do("GET", fleetapi.PathAccessCheck, nil, &x)
	}
	switch {
	case err != nil:
		return err
	case !x.OK:
		return errors.New(x.Warning)
	}
	if x.Warning != "" {
		fmt.Println("ok, with a warning:", x.Warning)
		return nil
	}
	fmt.Println("ok")
	return nil
}
