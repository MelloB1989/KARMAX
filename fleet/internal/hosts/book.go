package hosts

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Reach is how a host is reached.
type Reach string

const (
	ReachTailnet Reach = "tailnet" // at its tailnet address
	ReachSSH     Reach = "ssh"     // at its own loopback, through ssh
	ReachLocal   Reach = "local"   // at this machine's loopback
)

// Host is a saved machine that serves a desk. ID is made once, never changes
// and names its state folder. Name is unique, and what a person types.
type Host struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Reach   Reach     `json:"reach"`
	URL     string    `json:"url"`
	SSH     string    `json:"ssh,omitempty"`     // [user@]host[:port], ssh's port; URL is the service's address there
	Tailnet string    `json:"tailnet,omitempty"` // the one it is on
	Profile string    `json:"profile,omitempty"` // Tailscale's account for that tailnet
	Seen    time.Time `json:"seen,omitzero"`     // when it last answered
	// Account is the number of the account of this machine that runs the host,
	// when a person said it is neither their own nor root; 0 when they did not.
	Account int `json:"account,omitempty"`
}

// record is a Host with what only this package needs.
type record struct {
	Host
	Label   string `json:"label,omitempty"`   // a fleet's name, as fleets name gave it
	Machine string `json:"machine,omitempty"` // the peer's short name
	Device  string `json:"device,omitempty"`  // Tailscale's ID of the device, from the first contact
	// Unconfirmed: Device took the place of another one without the person's
	// word, so no token goes to it until they add the host again.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
	// Old is the address under which an older fleetctl has it in fleets.json.
	Old string `json:"old,omitempty"`
	// Shared: its folder is the one an older fleetctl keeps for the tailnet.
	Shared bool `json:"shared,omitempty"`
	// unsure: Shared, but fleets.json cannot be read, so the folder may be another's by now.
	unsure bool
	// left: the folder that it was taken over with changed hosts in an older fleetctl.
	left bool
	// LAN is where the host listens on its local networks, and its key.
	LAN *lanRecord `json:"lan,omitempty"`
}

// bookFile is hosts.json.
type bookFile struct {
	Hosts []record `json:"hosts"`
	// Defaults is the host of each tailnet that a command without --host uses.
	Defaults map[string]string `json:"defaults,omitempty"`
	// Chosen is a host off the tailnets that such a command uses instead.
	Chosen string `json:"chosen,omitempty"`
	// Taken are the entries of fleets.json that were taken over, so that a
	// removed host does not come back.
	Taken []string `json:"taken,omitempty"`
	// Apart are the tailnets for which an older fleetctl went on to another
	// host: whose its folder's files are is not known, and no host here has it.
	Apart []string `json:"apart,omitempty"`
}

// Book is the saved hosts, in hosts.json. Every call reads the file, so what
// another process saved counts at once.
type Book struct {
	dir string

	mu         sync.Mutex
	ways       map[string]*http.Transport // by host ID: its connections through ssh
	from       string                     // the session that its clients write as
	seen       tailscaleSeen
	lans       map[string]*lanPath  // by host ID: its local way
	lanAsked   map[string]time.Time // by host ID: when its local network was last asked for
	lanRegiven map[string]time.Time // by host ID: when a key it forgot was last given again
}

const (
	hostsJSON  = "hosts.json"
	fleetsJSON = "fleets.json"
)

// Open is the book in dir, "" for the folder of fleetctl's own files.
func Open(dir string) (*Book, error) {
	if dir == "" {
		d, err := ConfigDir()
		if err != nil {
			return nil, err
		}
		dir = d
	}
	b := &Book{dir: dir, ways: map[string]*http.Transport{}, lans: map[string]*lanPath{}, lanAsked: map[string]time.Time{}}
	_, err := b.read()
	return b, err
}

func (b *Book) path() string { return filepath.Join(b.dir, hostsJSON) }

// load reads the file, and adds what fleets.json has that was never taken over.
func (b *Book) load() (f bookFile, changed bool, err error) {
	raw, err := os.ReadFile(b.path())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return f, false, err
	default:
		if err := json.Unmarshal(raw, &f); err != nil {
			return bookFile{}, false, fmt.Errorf("the saved hosts in %s cannot be read (%w): mend the file, or move it away to start anew", b.path(), err)
		}
	}
	for i, h := range f.Hosts { // the ID names a folder that Remove deletes
		if !idShape.MatchString(h.ID) || f.byID(h.ID) != &f.Hosts[i] || h.Shared && h.Tailnet == "" {
			return bookFile{}, false, fmt.Errorf("the saved hosts in %s cannot be used: host %d has no proper id", b.path(), i+1)
		}
	}
	if f.Defaults == nil {
		f.Defaults = map[string]string{}
	}
	fleets, err := readFleets(b.dir)
	if err != nil { // it is read again next time
		for i := range f.Hosts {
			f.Hosts[i].unsure = f.Hosts[i].Shared
		}
		return f, false, nil
	}
	n := len(f.Taken)
	f.Taken = slices.DeleteFunc(f.Taken, func(k string) bool { // out of the file: if it comes back, it was saved again
		return !slices.ContainsFunc(fleets, func(o Fleet) bool { return o.takenKey() == k })
	})
	changed = len(f.Taken) != n
	for _, old := range fleets {
		if old.Tailnet == "" || old.URL == "" {
			continue
		}
		for i := range f.Hosts {
			if h := &f.Hosts[i]; h.Shared && h.Tailnet == old.Tailnet && h.URL != old.URL && h.Old != old.URL {
				h.Shared, changed = false, true
				if !slices.Contains(f.Apart, old.Tailnet) {
					f.Apart = append(f.Apart, old.Tailnet)
				}
			}
		}
		if slices.Contains(f.Taken, old.takenKey()) {
			continue
		}
		f.Taken, changed = append(f.Taken, old.takenKey()), true
		if h := f.at(old.Tailnet, old.URL); h != nil {
			h.Old = old.URL
		} else {
			sum := sha256.Sum256([]byte(old.takenKey()))
			h := f.add(old)
			h.Old = old.URL
			if id := hex.EncodeToString(sum[:8]); f.byID(id) == nil {
				h.ID = id // every process that takes it over makes the same one
			}
		}
	}
	for i := range f.Hosts {
		h := &f.Hosts[i]
		h.left = h.Old != "" && !h.Shared && slices.Contains(f.Apart, h.Tailnet)
	}
	return f, changed, nil
}

func (f Fleet) takenKey() string { return f.Tailnet + " " + f.URL }

// readFleets is dir's fleets.json: none when there is no such file, an error
// when it cannot be read.
func readFleets(dir string) ([]Fleet, error) {
	b, err := os.ReadFile(filepath.Join(dir, fleetsJSON))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f struct{ Fleets []Fleet }
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return f.Fleets, nil
}

// read is the book now. A takeover of the older files is kept when it can
// be; when not (the lock is held by the caller, or the folder cannot be
// written) the hosts still work, and the next read makes the same of them.
func (b *Book) read() (bookFile, error) {
	f, changed, err := b.load()
	if err != nil || !changed || !savingFleets.TryLock() {
		return f, err
	}
	defer lockFileIn(b.dir)()
	kept := f
	if err := b.editLocked(func(g *bookFile) error { kept = *g; return nil }); err != nil {
		return f, nil
	}
	return kept, nil
}

// edit changes the book under the lock that every fleetctl takes; what do
// refuses is not written.
func (b *Book) edit(do func(f *bookFile) error) error {
	defer lockDir(b.dir)()
	return b.editLocked(do)
}

func (b *Book) editLocked(do func(f *bookFile) error) error {
	f, _, err := b.load()
	if err != nil {
		return err
	}
	if err := do(&f); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if old, err := os.ReadFile(b.path()); err == nil && string(old) == string(raw) {
		return nil
	}
	if err := os.MkdirAll(b.dir, 0o755); err != nil {
		return err
	}
	return WriteWhole(b.path(), raw, 0o600)
}

func (f *bookFile) byID(id string) *record {
	for i := range f.Hosts {
		if f.Hosts[i].ID == id {
			return &f.Hosts[i]
		}
	}
	return nil
}

func (f *bookFile) at(tailnet, url string) *record {
	for i := range f.Hosts {
		if h := &f.Hosts[i]; h.Reach == ReachTailnet && h.Tailnet == tailnet && h.URL == url {
			return h
		}
	}
	return nil
}

// on is how many hosts are saved on tailnet.
func (f *bookFile) on(tailnet string) (n int) {
	for _, h := range f.Hosts {
		if h.Reach == ReachTailnet && h.Tailnet == tailnet {
			n++
		}
	}
	return n
}

// defaultOf is the host that tailnet's commands use: the one chosen, else the first saved.
func (f *bookFile) defaultOf(tailnet string) *record {
	if h := f.byID(f.Defaults[tailnet]); h != nil && h.Tailnet == tailnet {
		return h
	}
	for i := range f.Hosts {
		if h := &f.Hosts[i]; h.Reach == ReachTailnet && h.Tailnet == tailnet {
			return h
		}
	}
	return nil
}

// add saves fl as a new host. The first host of a tailnet has the folder that
// an older fleetctl keeps for that tailnet; any other has its own, so no two
// share a token.
func (f *bookFile) add(fl Fleet) *record {
	h := record{Host: Host{ID: newID(), Reach: ReachTailnet, URL: fl.URL, Tailnet: fl.Tailnet, Profile: fl.Profile, Seen: fl.Reached},
		Label: fl.Label, Machine: fl.Host, Device: fl.Device}
	first, _, _ := strings.Cut(fl.Tailnet, ".")
	h.Name = f.freeName(cmp.Or(fl.Label, fl.Host, first), "")
	h.Shared = !slices.Contains(f.Apart, fl.Tailnet) && !slices.ContainsFunc(f.Hosts, func(o record) bool { return o.Tailnet == fl.Tailnet && o.Shared })
	f.Hosts = append(f.Hosts, h)
	return &f.Hosts[len(f.Hosts)-1]
}

var idShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// plainName is s as a name: no spaces, no slash (it stands before a session's
// name), nothing a terminal would act on.
func plainName(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r == '/' || !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)), "-")
	s = strings.TrimLeft(s, "-")
	if r := []rune(s); len(r) > maxName {
		s = string(r[:maxName])
	}
	return s
}

const maxName = 60

// freeName is s as a name that no host but id has.
func (f *bookFile) freeName(s, id string) string {
	s = cmp.Or(plainName(s), "host")
	n := s
	for i := 2; f.named(n, id) != nil; i++ {
		n = fmt.Sprintf("%s-%d", s, i)
	}
	return n
}

// named is the host called n, or whose ID is n, other than id.
func (f *bookFile) named(n, id string) *record {
	for i := range f.Hosts {
		if h := &f.Hosts[i]; h.ID != id && (strings.EqualFold(h.Name, n) || h.ID == n) {
			return h
		}
	}
	return nil
}

// folder is where h's own files are.
func (b *Book) folder(h *record) string {
	if h.Shared {
		return filepath.Join(b.dir, "fleets", FleetKey(h.Tailnet))
	}
	return filepath.Join(b.dir, "hosts", h.ID)
}

// List is every saved host, in the order they were saved.
func (b *Book) List() []Host {
	f, err := b.read()
	if err != nil {
		return nil
	}
	out := make([]Host, len(f.Hosts))
	for i := range f.Hosts {
		out[i] = f.Hosts[i].Host
	}
	return out
}

// Find is the host q names: by name, by ID, or by the beginning of one name only.
func (b *Book) Find(q string) (Host, error) {
	f, err := b.read()
	if err != nil {
		return Host{}, err
	}
	if q = strings.TrimSpace(q); q == "" {
		return Host{}, errors.New("no host is named")
	}
	if h := f.named(q, ""); h != nil {
		return h.Host, nil
	}
	var got []Host
	var names []string
	for _, h := range f.Hosts {
		if strings.HasPrefix(strings.ToLower(h.Name), strings.ToLower(q)) {
			got, names = append(got, h.Host), append(names, h.Name)
		}
	}
	switch len(got) {
	case 0:
		return Host{}, fmt.Errorf("no saved host is %q: %s hosts ls lists them", q, Program)
	case 1:
		return got[0], nil
	}
	return Host{}, fmt.Errorf("%q is the beginning of several hosts: %s", q, strings.Join(names, ", "))
}

// Program is the command that messages tell a person to run.
var Program = "fleetctl"

var errNoHost = errors.New("this host is not saved any more")

// Rename gives a host another name.
func (b *Book) Rename(id, name string) error {
	return b.edit(func(f *bookFile) error {
		h := f.byID(id)
		if h == nil {
			return errNoHost
		}
		if err := f.mayBe(name, id); err != nil {
			return err
		}
		h.Name = name
		if h.Reach == ReachTailnet {
			h.Label = name
		}
		return nil
	})
}

// mayBe: name is one that host id can have.
func (f *bookFile) mayBe(name, id string) error {
	if name == "" || plainName(name) != name {
		return fmt.Errorf("%q cannot be a host's name: at most %d characters, no spaces and no slash", name, maxName)
	}
	if o := f.named(name, id); o != nil {
		return fmt.Errorf("there is a host called %s already", o.Name)
	}
	return nil
}

// Remove forgets a host, its token and its state.
func (b *Book) Remove(id string) error {
	err := b.edit(func(f *bookFile) error {
		h := f.byID(id)
		if h == nil {
			return errNoHost
		}
		return b.drop(f, h)
	})
	b.closeWay(id)
	if err == nil {
		b.dropLANKey(id)
	}
	return err
}

// drop takes h out of f, with its folder and what an older fleetctl kept of it.
func (b *Book) drop(f *bookFile, h *record) error {
	if h.unsure {
		return fmt.Errorf("%s cannot be read, so whose the files in %s are is not known: nothing was removed; mend that file or move it away first", filepath.Join(b.dir, fleetsJSON), b.folder(h))
	}
	if err := os.RemoveAll(b.folder(h)); err != nil { // its token must not outlive it
		return err
	}
	if old, err := readFleets(b.dir); err == nil && h.Reach == ReachTailnet {
		its := func(o Fleet) bool { return o.Tailnet == h.Tailnet && (o.URL == h.URL || h.Shared && o.URL == h.Old) }
		if left := slices.DeleteFunc(slices.Clone(old), its); len(left) != len(old) {
			raw, err := json.MarshalIndent(struct {
				Fleets []Fleet `json:"fleets"`
			}{left}, "", "  ")
			if err != nil {
				return err
			}
			if err := WriteWhole(filepath.Join(b.dir, fleetsJSON), append(raw, '\n'), 0o600); err != nil {
				return err
			}
			for _, o := range old {
				if its(o) {
					f.Taken = slices.DeleteFunc(f.Taken, func(k string) bool { return k == o.takenKey() })
				}
			}
		}
	}
	id := h.ID
	f.Hosts = slices.DeleteFunc(f.Hosts, func(o record) bool { return o.ID == id })
	for tn, d := range f.Defaults {
		if d == id {
			delete(f.Defaults, tn)
		}
	}
	if f.Chosen == id {
		f.Chosen = ""
	}
	return nil
}

// StateFile is where a host keeps the file name, as desk-ui.json.
func (b *Book) StateFile(id, name string) (string, error) {
	f, err := b.read()
	if err != nil {
		return "", err
	}
	h := f.byID(id)
	if h == nil {
		return "", errNoHost
	}
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return "", fmt.Errorf("%q is not a file's name", name)
	}
	return filepath.Join(b.folder(h), name), nil
}

// token is what is kept of the owner's token of h, "" for none.
func (b *Book) token(h *record) (string, error) {
	if h.unsure {
		NoteToken(fmt.Sprintf("the token kept for %s is not used: %s cannot be read, so whose it is now is not known", h.Name, filepath.Join(b.dir, fleetsJSON)))
		return "", nil
	}
	own := filepath.Join(b.folder(h), TokenFile)
	tok, err := ReadOperatorToken(own)
	if tok == "" && err == nil && h.left {
		file := filepath.Join(b.dir, "fleets", FleetKey(h.Tailnet), TokenFile)
		if _, err := os.Stat(file); err == nil {
			NoteToken(fmt.Sprintf("the token in %s is not used for %s: an older fleetctl moved that folder to another host, so whose it is is not known; if it is this host's, copy it to %s", file, h.Name, own))
		}
	}
	return tok, err
}
