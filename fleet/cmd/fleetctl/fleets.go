package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// A fleet's own files, under fleetDir; the first two are also the single ones' names.
const (
	deskUIFile  = "desk-ui.json"
	filesUIFile = "files-ui.json"
	tokenFile   = "operator.token"
)

// legacyTokenFile is the single token the migration reads (tests repoint it).
var legacyTokenFile = operatorTokenFile

// configDir is fleetctl's own directory, serverFile's.
func configDir() (string, error) {
	p, err := serverFile()
	if err != nil {
		return "", err
	}
	return filepath.Dir(p), nil
}

// fleetKey is tailnet as one safe path element; a name it had to change gains a hash, so no two share one.
func fleetKey(tailnet string) string {
	k := []byte(tailnet)
	for i, b := range k {
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("._@-", b) >= 0) {
			k[i] = '_'
		}
	}
	s := string(k)
	if s == "" || s == "." || s == ".." {
		s = "_"
	}
	if s == tailnet {
		return s
	}
	sum := sha256.Sum256([]byte(tailnet))
	return s + "-" + hex.EncodeToString(sum[:4])
}

// fleetDir is where tailnet's fleet keeps its own files.
func fleetDir(tailnet string) (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fleets", fleetKey(tailnet)), nil
}

// fleetFile is tailnet's own file name, after the single files went to their fleet.
func fleetFile(tailnet, name string) (string, error) {
	_ = migrateSingleFiles() // it never blocks a command
	dir, err := fleetDir(tailnet)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// statePaths is where the TUI keeps its choices for tailnet's fleet; with none followed, the single files.
func statePaths(tailnet string) (desk, files string) {
	if tailnet == "" {
		dir, err := configDir()
		if err != nil {
			return "", ""
		}
		return filepath.Join(dir, deskUIFile), filepath.Join(dir, filesUIFile)
	}
	desk, err := fleetFile(tailnet, deskUIFile)
	if err != nil {
		return "", ""
	}
	return desk, filepath.Join(filepath.Dir(desk), filesUIFile)
}

// writeWhole writes p through a rename, so a reader never sees half.
func writeWhole(p string, b []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

var migrating sync.Mutex

// migrateSingleFiles copies, once, the files an older fleetctl kept for every
// fleet to the one they were for: the saved server's, else the only one.
// Whose they are is decided the first time and never again.
func migrateSingleFiles() error {
	migrating.Lock()
	defer migrating.Unlock()
	dir, err := configDir()
	if err != nil {
		return err
	}
	mark := filepath.Join(dir, "fleets", "legacy")
	b, err := os.ReadFile(mark)
	if errors.Is(err, os.ErrNotExist) {
		owner := savedServer()
		if all := loadFleets(); owner == "" && len(all) == 1 {
			owner = all[0].URL
		}
		if err := os.MkdirAll(filepath.Dir(mark), 0o700); err != nil {
			return err
		}
		b = []byte(owner + "\n")
		err = writeWhole(mark, b, 0o600)
	}
	if err != nil {
		return err
	}
	owner, rest, _ := strings.Cut(string(b), "\n")
	if owner == "" || strings.TrimSpace(rest) == "applied" {
		return nil
	}
	f, ok := fleetWithURL(owner)
	if !ok {
		return nil
	}
	to, err := fleetDir(f.Tailnet)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, n := range []string{deskUIFile, filesUIFile} {
		if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
			if err := writeNew(filepath.Join(to, n), b); err != nil {
				return err
			}
		}
	}
	if tok, err := readOperatorToken(legacyTokenFile()); err == nil && tok != "" {
		if err := writeNew(filepath.Join(to, tokenFile), []byte(tok+"\n")); err != nil {
			return err
		}
	}
	return writeWhole(mark, []byte(owner+"\napplied\n"), 0o600)
}

// writeNew writes p, 0600, unless it is there.
func writeNew(p string, b []byte) error {
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeWhole(p, b, 0o600)
}

// lastFile names the tailnet last used, for when Tailscale cannot say.
func lastFile() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fleets", "last"), nil
}

// saveLast records tailnet as the last one used; "" clears it.
func saveLast(tailnet string) {
	p, err := lastFile()
	if err != nil {
		return
	}
	var b []byte
	if tailnet != "" {
		b = []byte(tailnet + "\n")
	}
	if old, err := os.ReadFile(p); err == nil && string(old) == string(b) {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o700) == nil {
		_ = writeWhole(p, b, 0o600)
	}
}

// lastFleet is the fleet last used through Tailscale.
func lastFleet() (savedFleet, bool) {
	p, err := lastFile()
	if err != nil {
		return savedFleet{}, false
	}
	b, err := os.ReadFile(p)
	tn := strings.TrimSpace(string(b))
	if err != nil || tn == "" {
		return savedFleet{}, false
	}
	return fleetOn(tn)
}

// fleetWithURL is the one saved fleet at u; none when several are.
func fleetWithURL(u string) (savedFleet, bool) {
	var got []savedFleet
	for _, f := range loadFleets() {
		if f.URL == u {
			got = append(got, f)
		}
	}
	if len(got) != 1 {
		return savedFleet{}, false
	}
	return got[0], true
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
