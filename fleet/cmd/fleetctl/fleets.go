package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"
)

// savedFleet is a fleetd this machine reached on a tailnet: the one every
// command talks to while it is on that tailnet.
type savedFleet struct {
	Tailnet string    `json:"tailnet"`
	URL     string    `json:"url"`
	Host    string    `json:"host"`
	Reached time.Time `json:"reached,omitzero"`
}

// fleetsFile keeps the saved fleets, one per tailnet, beside serverFile.
func fleetsFile() (string, error) {
	p, err := serverFile()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "fleets.json"), nil
}

// loadFleets is every saved fleet; none when there is no file.
func loadFleets() []savedFleet {
	p, err := fleetsFile()
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var f struct{ Fleets []savedFleet }
	_ = json.Unmarshal(b, &f)
	return f.Fleets
}

// fleetOn is the fleet saved for tailnet.
func fleetOn(tailnet string) (savedFleet, bool) {
	for _, f := range loadFleets() {
		if f.Tailnet == tailnet {
			return f, true
		}
	}
	return savedFleet{}, false
}

// saveFleets writes fleets whole, through a rename so a reader never sees half.
func saveFleets(fleets []savedFleet) error {
	p, err := fleetsFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(struct {
		Fleets []savedFleet `json:"fleets"`
	}{fleets}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".fleets-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// saveFleet saves f as its tailnet's fleet, in place of any other.
func saveFleet(f savedFleet) error {
	all := loadFleets()
	for i := range all {
		if all[i].Tailnet == f.Tailnet {
			all[i] = f
			return saveFleets(all)
		}
	}
	return saveFleets(append(all, f))
}

// touchFleet records that tailnet's fleet answered at t.
func touchFleet(tailnet string, t time.Time) {
	all := loadFleets()
	for i := range all {
		if all[i].Tailnet == tailnet {
			all[i].Reached = t
			_ = saveFleets(all)
			return
		}
	}
}

// fleetsCmd: fleets [--json] | fleets forget <tailnet>. Lists the fleet
// saved for each tailnet, how traffic to the current one flows, and marks it.
func fleetsCmd(args []string) error {
	const use = "usage: fleetctl fleets [--json] | fleetctl fleets forget <tailnet>"
	if len(args) > 0 && args[0] == "forget" {
		if len(args) != 2 {
			return errors.New(use)
		}
		all := loadFleets()
		for i, f := range all {
			if f.Tailnet == args[1] {
				if err := saveFleets(append(all[:i:i], all[i+1:]...)); err != nil {
					return err
				}
				fmt.Printf("forgot the fleet on %s (%s)\n", f.Tailnet, f.URL)
				return nil
			}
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
	st, _ := currentTailnet(true)
	for _, f := range loadFleets() {
		r := fleetRow{savedFleet: f}
		if st != nil && st.Tailnet == f.Tailnet {
			r.Current, r.Path = true, pathTo(st, f.URL, f.Host)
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
	savedFleet
	Path    string `json:"path,omitempty"`
	Current bool   `json:"current"`
}

func printFleets(w io.Writer, rows []fleetRow, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  TAILNET\tHOST\tURL\tPATH\tREACHED")
	for _, r := range rows {
		mark, path := " ", r.Path
		if r.Current {
			mark = "*"
		}
		if path == "" {
			path = "-"
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\n", mark, r.Tailnet, r.Host, r.URL, path, seenAgo(r.Reached, now))
	}
	_ = tw.Flush()
}
