// Package hosts is the machines a person saved whose desks they use: how each is
// reached, whose token goes where, and the client that talks to it. fleetctl and
// fleetdesk share it.
package hosts

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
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

	ID      string `json:"-"` // of its host in the book
	Device  string `json:"-"` // Tailscale's ID of the device that answered, "" when not known
	Trusted bool   `json:"-"` // that device is this person's own, or tagged
	Named   bool   `json:"-"` // the person named this address now: whatever device is there is what they mean
}

func (h *record) fleet() Fleet {
	return Fleet{Tailnet: h.Tailnet, URL: h.URL, Host: h.Machine, Reached: h.Seen, Label: h.Label, Profile: h.Profile, ID: h.ID, Device: h.Device}
}

// LoadFleets is the host that each tailnet's commands use; none when nothing is saved.
func LoadFleets() []Fleet {
	b, err := Open("")
	if err != nil {
		return nil
	}
	f, err := b.read()
	if err != nil {
		return nil
	}
	var out []Fleet
	for i := range f.Hosts {
		if h := &f.Hosts[i]; h.Reach == ReachTailnet && f.defaultOf(h.Tailnet) == h {
			out = append(out, h.fleet())
		}
	}
	return out
}

// AllFleets is every host saved on a tailnet, also several on one.
func AllFleets() []Fleet {
	b, err := Open("")
	if err != nil {
		return nil
	}
	f, _ := b.read()
	var out []Fleet
	for i := range f.Hosts {
		if h := &f.Hosts[i]; h.Reach == ReachTailnet {
			out = append(out, h.fleet())
		}
	}
	return out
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

var savingFleets sync.Mutex

// LockFleets is held from a read of fleetctl's own files to the write of what
// they became, against this process and any other; what it returns ends it.
func LockFleets() (unlock func()) {
	dir, err := ConfigDir()
	if err != nil {
		savingFleets.Lock()
		return savingFleets.Unlock
	}
	return lockDir(dir)
}

func lockDir(dir string) (unlock func()) {
	savingFleets.Lock()
	return lockFileIn(dir)
}

// lockFileIn takes dir's lock file; the caller holds savingFleets, which the end of it releases.
func lockFileIn(dir string) (unlock func()) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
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

// SaveFleet saves f and makes it its tailnet's default host. Another host
// saved on that tailnet stays, with its own token.
func SaveFleet(f Fleet) error {
	defer LockFleets()()
	return SaveFleets([]Fleet{f})
}

// SaveFleets is SaveFleet for each of fleets; the caller holds LockFleets.
func SaveFleets(fleets []Fleet) error {
	b, err := Open("")
	if err != nil {
		return err
	}
	return b.editLocked(func(f *bookFile) error {
		for _, fl := range fleets {
			if _, err := b.put(f, fl); err != nil {
				return err
			}
			f.Chosen = ""
		}
		return nil
	})
}

// put is fl in f as its tailnet's default: the host with its device, at
// whatever address, else the one at its address, else a new one.
func (b *Book) put(f *bookFile, fl Fleet) (*record, error) {
	was := f.defaultOf(fl.Tailnet)
	h := f.withDevice(fl.Tailnet, fl.Device)
	if h == nil {
		h = f.at(fl.Tailnet, fl.URL)
		if h != nil && h.Device != "" && fl.Device != "" && fl.Named && !fl.Trusted {
			// Another's device has the address now. It is another host, and gets no token.
			if err := b.drop(f, h); err != nil {
				return nil, err
			}
			h, was = nil, f.defaultOf(fl.Tailnet)
		}
	}
	if was != nil && was != h {
		fl.Profile = cmp.Or(fl.Profile, was.Profile) // the tailnet's
		if fl.Label == "" && was.Machine == fl.Host {
			fl.Label, was.Label = was.Label, ""
		}
	}
	if h == nil {
		h = f.add(fl)
	} else {
		h.URL, h.Machine = fl.URL, fl.Host
		h.Label, h.Profile = cmp.Or(fl.Label, h.Label), cmp.Or(fl.Profile, h.Profile)
		if fl.Device != "" && (h.Device == "" || fl.Named) { // else another device waits for the person's word, see itself
			h.Device, h.Unconfirmed = fl.Device, false
		}
		if !fl.Reached.IsZero() {
			h.Seen = fl.Reached
		}
	}
	f.Defaults[fl.Tailnet] = h.ID
	return h, nil
}

func (f *bookFile) withDevice(tailnet, device string) *record {
	for i := range f.Hosts {
		if h := &f.Hosts[i]; device != "" && h.Device == device && h.Tailnet == tailnet && h.Reach == ReachTailnet {
			return h
		}
	}
	return nil
}

// TouchFleet records that tailnet's fleet answered at t.
func TouchFleet(tailnet string, t time.Time) {
	_ = EditFleet(tailnet, func(f *Fleet) { f.Reached = t })
}

// EditFleet changes the host that tailnet's commands use, when there is one:
// its name, account and the time it answered.
func EditFleet(tailnet string, edit func(f *Fleet)) error {
	b, err := Open("")
	if err != nil {
		return err
	}
	return b.edit(func(f *bookFile) error {
		h := f.defaultOf(tailnet)
		if h == nil {
			return nil
		}
		fl := h.fleet()
		edit(&fl)
		if fl.Label != h.Label && fl.Label != "" {
			h.Name = f.freeName(fl.Label, h.ID)
		}
		h.Label, h.Profile, h.Seen = fl.Label, fl.Profile, fl.Reached
		return nil
	})
}

// ChooseTailnets makes commands use the tailnet's host again, after one off
// the tailnets was chosen.
func ChooseTailnets() error {
	b, err := Open("")
	if err != nil {
		return err
	}
	return b.edit(func(f *bookFile) error { f.Chosen = ""; return nil })
}

// ForgetFleet removes the host that tailnet's commands use, with its token
// and its state, and is what it was.
func ForgetFleet(tailnet string) (Fleet, bool, error) {
	b, err := Open("")
	if err != nil {
		return Fleet{}, false, err
	}
	fl, ok := FleetOn(tailnet)
	if !ok {
		return Fleet{}, false, nil
	}
	return fl, true, b.Remove(fl.ID)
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

// HostDir is where the host id keeps its own files.
func HostDir(id string) (string, error) {
	b, err := Open("")
	if err != nil {
		return "", err
	}
	p, err := b.StateFile(id, TokenFile)
	return filepath.Dir(p), err
}

// FleetDir is where the host that tailnet's commands use keeps its own files.
func FleetDir(tailnet string) (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	if b, err := Open(""); err == nil {
		if f, err := b.read(); err == nil {
			if h := f.defaultOf(tailnet); h != nil {
				return b.folder(h), nil
			}
		}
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
	if err == nil {
		err = tmp.Sync() // before the rename, or a power cut could leave an empty file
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
