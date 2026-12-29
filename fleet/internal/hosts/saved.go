// Package hosts is the machines a person saved whose desks they use: how each is
// reached, whose token goes where, and the client that talks to it. fleetctl and
// fleetdesk share it.
package hosts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ServerFile is where connect keeps the fleetd it reached: for a machine
// that is not a fleet host, the one every command talks to.
func ServerFile() (string, error) {
	if p := os.Getenv("FLEETCTL_SERVER_FILE"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fleetctl", "server"), nil
}

// SavedServer is the fleetd connect saved, "" when none.
func SavedServer() string {
	p, err := ServerFile()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Fleet is a fleetd this machine reached on a tailnet: the one every
// command talks to while it is on that tailnet.
type Fleet struct {
	Tailnet string    `json:"tailnet"`
	URL     string    `json:"url"`
	Host    string    `json:"host"`
	Reached time.Time `json:"reached,omitzero"`
	Label   string    `json:"label,omitempty"`   // fleets name's
	Profile string    `json:"profile,omitempty"` // the Tailscale account it was last seen on
}

// fleetsFile keeps the saved fleets, one per tailnet, beside ServerFile.
func fleetsFile() (string, error) {
	p, err := ServerFile()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "fleets.json"), nil
}

// LoadFleets is every saved fleet; none when there is no file.
func LoadFleets() []Fleet {
	p, err := fleetsFile()
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var f struct{ Fleets []Fleet }
	_ = json.Unmarshal(b, &f)
	return f.Fleets
}

// FleetOn is the fleet saved for tailnet.
func FleetOn(tailnet string) (Fleet, bool) {
	for _, f := range LoadFleets() {
		if f.Tailnet == tailnet {
			return f, true
		}
	}
	return Fleet{}, false
}

// SaveFleets writes fleets whole, through a rename so a reader never sees half.
func SaveFleets(fleets []Fleet) error {
	p, err := fleetsFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(struct {
		Fleets []Fleet `json:"fleets"`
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

var savingFleets sync.Mutex

// LockFleets is held from a read of fleetctl's own files to the write of what
// they became, against this process and any other; what it returns ends it.
func LockFleets() (unlock func()) {
	savingFleets.Lock()
	dir, err := ConfigDir()
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err != nil {
		return savingFleets.Unlock
	}
	f, err := os.OpenFile(filepath.Join(dir, "fleets.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return savingFleets.Unlock
	}
	_ = LockFile(f)
	return func() {
		f.Close()
		savingFleets.Unlock()
	}
}

// SaveFleet saves f as its tailnet's fleet, in place of any other, whose
// label and account it keeps when it has none.
func SaveFleet(f Fleet) error {
	defer LockFleets()()
	all := LoadFleets()
	for i := range all {
		if all[i].Tailnet == f.Tailnet {
			if f.Label == "" {
				f.Label = all[i].Label
			}
			if f.Profile == "" {
				f.Profile = all[i].Profile
			}
			all[i] = f
			return SaveFleets(all)
		}
	}
	return SaveFleets(append(all, f))
}

// TouchFleet records that tailnet's fleet answered at t.
func TouchFleet(tailnet string, t time.Time) {
	_ = EditFleet(tailnet, func(f *Fleet) { f.Reached = t })
}

// EditFleet changes tailnet's saved fleet, when there is one.
func EditFleet(tailnet string, edit func(f *Fleet)) error {
	defer LockFleets()()
	all := LoadFleets()
	for i := range all {
		if all[i].Tailnet == tailnet {
			edit(&all[i])
			return SaveFleets(all)
		}
	}
	return nil
}

// A fleet's own files, under FleetDir; the first two are also the single ones' names.
const (
	DeskUIFile  = "desk-ui.json"
	FilesUIFile = "files-ui.json"
	TokenFile   = "operator.token"
)

// ConfigDir is fleetctl's own directory, ServerFile's.
func ConfigDir() (string, error) {
	p, err := ServerFile()
	if err != nil {
		return "", err
	}
	return filepath.Dir(p), nil
}

// FleetKey is tailnet as one safe path element; a name it had to change gains a hash, so no two share one.
func FleetKey(tailnet string) string {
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

// FleetDir is where tailnet's fleet keeps its own files.
func FleetDir(tailnet string) (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fleets", FleetKey(tailnet)), nil
}

// FleetFile is tailnet's own file name, after the single files went to their fleet.
func FleetFile(tailnet, name string) (string, error) {
	_ = MigrateSingleFiles() // it never blocks a command
	dir, err := FleetDir(tailnet)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// StatePaths is where the TUI keeps its choices for tailnet's fleet; with none followed, the single files.
func StatePaths(tailnet string) (desk, files string) {
	if tailnet == "" {
		dir, err := ConfigDir()
		if err != nil {
			return "", ""
		}
		return filepath.Join(dir, DeskUIFile), filepath.Join(dir, FilesUIFile)
	}
	desk, err := FleetFile(tailnet, DeskUIFile)
	if err != nil {
		return "", ""
	}
	return desk, filepath.Join(filepath.Dir(desk), FilesUIFile)
}

// WriteWhole writes p through a rename, so a reader never sees half.
func WriteWhole(p string, b []byte, mode os.FileMode) error {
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

// writeNew writes p, 0600, unless it is there.
func writeNew(p string, b []byte) error {
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return WriteWhole(p, b, 0o600)
}

// lastFile names the tailnet last used, for when Tailscale cannot say.
func lastFile() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "fleet-last"), nil
}

// SaveLast records tailnet as the last one used; "" clears it.
func SaveLast(tailnet string) {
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
		_ = WriteWhole(p, b, 0o600)
	}
}

// LastFleet is the fleet last used through Tailscale.
func LastFleet() (Fleet, bool) {
	p, err := lastFile()
	if err != nil {
		return Fleet{}, false
	}
	b, err := os.ReadFile(p)
	tn := strings.TrimSpace(string(b))
	if err != nil || tn == "" {
		return Fleet{}, false
	}
	return FleetOn(tn)
}

// FleetWithURL is the one saved fleet at u; none when several are.
func FleetWithURL(u string) (Fleet, bool) {
	var got []Fleet
	for _, f := range LoadFleets() {
		if f.URL == u {
			got = append(got, f)
		}
	}
	if len(got) != 1 {
		return Fleet{}, false
	}
	return got[0], true
}

// FindFleet is the fleet q names: by tailnet, else label, else host.
func FindFleet(all []Fleet, q string) (Fleet, error) {
	for _, name := range []func(Fleet) string{
		func(f Fleet) string { return f.Tailnet },
		func(f Fleet) string { return f.Label },
		func(f Fleet) string { return f.Host },
	} {
		var got []Fleet
		var tns []string
		for _, f := range all {
			if n := name(f); n != "" && strings.EqualFold(n, q) {
				got, tns = append(got, f), append(tns, f.Tailnet)
			}
		}
		switch {
		case len(got) == 1:
			return got[0], nil
		case len(got) > 1:
			return Fleet{}, fmt.Errorf("%q is several fleets (%s): name its tailnet", q, strings.Join(tns, ", "))
		}
	}
	return Fleet{}, fmt.Errorf("no saved fleet is %q: fleetctl fleets lists them", q)
}
