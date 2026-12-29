package fleetctl

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

const (
	hostAddUse = "host add NAME --spec FILE|- --until TIME"
	hostRmUse  = "host rm NAME [--drain 60m]"
	hostLsUse  = "host ls [--json]"
)

// hostSlice is how long one request waits for a host's jobs: a long drain is many, so none outlives a connection.
var hostSlice = 30 * time.Second

// buildHostCmd is `fleetctl host add|rm|ls`: the build hosts, and temporary ones that come and go while fleetd runs.
func buildHostCmd(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleetctl %s | %s | %s", hostAddUse, hostRmUse, hostLsUse)
	}
	switch sub, args := args[0], args[1:]; sub {
	case "add":
		return hostAdd(args)
	case "rm":
		return hostRm(args)
	case "ls":
		return hostLs(args)
	default:
		return fmt.Errorf("unknown host command %q (add, rm, ls)", sub)
	}
}

func hostAdd(args []string) error {
	var spec, until string
	_, pos, err := flags("host add", args, func(fs *flag.FlagSet) {
		fs.StringVar(&spec, "spec", "", "")
		fs.StringVar(&until, "until", "", "")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 || spec == "" || until == "" {
		return fmt.Errorf("usage: fleetctl %s", hostAddUse)
	}
	r := fleetapi.HostRequest{Name: pos[0]}
	if r.Until, err = time.Parse(time.RFC3339, until); err != nil {
		return fmt.Errorf("--until %q: want a time as RFC 3339, like 2026-01-02T15:04:05Z", until)
	}
	if spec == "-" {
		r.Spec, err = io.ReadAll(os.Stdin)
	} else {
		r.Spec, err = os.ReadFile(spec)
	}
	if err != nil {
		return err
	}
	if !json.Valid(r.Spec) {
		return errors.New("--spec: want JSON")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	if err := c.Do("POST", fleetapi.PathHosts, r, nil); err != nil {
		return err
	}
	fmt.Printf("%s added until %s\n", r.Name, until)
	return nil
}

// hostRm exits 0 once the host is gone and 4 while jobs still run there.
func hostRm(args []string) error {
	drain := time.Hour
	_, pos, err := flags("host rm", args, func(fs *flag.FlagSet) { fs.DurationVar(&drain, "drain", drain, "") })
	if err != nil {
		return err
	}
	if len(pos) != 1 || drain < 0 {
		return fmt.Errorf("usage: fleetctl %s", hostRmUse)
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	for end := time.Now().Add(drain); ; {
		wait := min(drain, hostSlice)
		if drain > 0 { // 0 would stop the jobs
			wait = max(min(wait, time.Until(end)), time.Millisecond)
		}
		err := c.Do("DELETE", fleetapi.PathHosts+"/"+url.PathEscape(pos[0])+"?drain="+wait.String(), nil, nil)
		var se *hosts.StatusError
		if !errors.As(err, &se) || se.Code != http.StatusConflict {
			return err
		}
		if !time.Now().Before(end) {
			fmt.Fprintln(os.Stderr, err)
			return exitCode{4}
		}
	}
}

func hostLs(args []string) error {
	var asJSON bool
	if _, _, err := flags("host ls", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	hosts := []fleetapi.BuildHost{}
	if err := c.Do("GET", fleetapi.PathHosts, nil, &hosts); err != nil {
		return err
	}
	if asJSON {
		return printJSON(hosts)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "HOST\tUNTIL\tJOBS\tSTATE")
	for _, h := range hosts {
		until, state := "-", "up"
		if h.Until != nil {
			until = h.Until.Local().Format("2006-01-02 15:04")
		}
		switch {
		case !h.Reachable:
			state = "no answer"
		case h.Disabled:
			state = "no new jobs"
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", h.Name, until, h.Jobs, state)
	}
	return w.Flush()
}
