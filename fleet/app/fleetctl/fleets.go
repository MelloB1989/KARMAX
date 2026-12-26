package fleetctl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// savedFleet is a fleetd this machine reached on a tailnet: the one every
// command talks to while it is on that tailnet.
type savedFleet struct {
	Tailnet string    `json:"tailnet"`
	URL     string    `json:"url"`
	Host    string    `json:"host"`
	Reached time.Time `json:"reached,omitzero"`
	Label   string    `json:"label,omitempty"`   // fleets name's
	Profile string    `json:"profile,omitempty"` // the Tailscale account it was last seen on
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

var savingFleets sync.Mutex

// lockFleets is held from a read of fleetctl's own files to the write of what
// they became, against this process and any other; what it returns ends it.
func lockFleets() (unlock func()) {
	savingFleets.Lock()
	dir, err := configDir()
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
	_ = lockFile(f)
	return func() {
		f.Close()
		savingFleets.Unlock()
	}
}

// saveFleet saves f as its tailnet's fleet, in place of any other, whose
// label and account it keeps when it has none.
func saveFleet(f savedFleet) error {
	defer lockFleets()()
	all := loadFleets()
	for i := range all {
		if all[i].Tailnet == f.Tailnet {
			if f.Label == "" {
				f.Label = all[i].Label
			}
			if f.Profile == "" {
				f.Profile = all[i].Profile
			}
			all[i] = f
			return saveFleets(all)
		}
	}
	return saveFleets(append(all, f))
}

// touchFleet records that tailnet's fleet answered at t.
func touchFleet(tailnet string, t time.Time) {
	_ = editFleet(tailnet, func(f *savedFleet) { f.Reached = t })
}

// editFleet changes tailnet's saved fleet, when there is one.
func editFleet(tailnet string, edit func(f *savedFleet)) error {
	defer lockFleets()()
	all := loadFleets()
	for i := range all {
		if all[i].Tailnet == tailnet {
			edit(&all[i])
			return saveFleets(all)
		}
	}
	return nil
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

// migrateSingleFiles copies, once, the files an older fleetctl kept for every
// fleet to the one they were for: the saved server's, else the only one.
// Whose they are is decided the first time and never again. The token is then
// set aside, off a fleet host: nothing else may send it.
func migrateSingleFiles() error {
	defer lockFleets()()
	dir, err := configDir()
	if err != nil {
		return err
	}
	mark := filepath.Join(dir, "fleet-legacy") // not under fleets/, whose names are tailnets'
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
	tok, err := readOperatorToken(legacyTokenFile())
	if err == nil && tok != "" {
		if err := writeNew(filepath.Join(to, tokenFile), []byte(tok+"\n")); err != nil {
			return err
		}
	}
	if err := writeWhole(mark, []byte(owner+"\napplied\n"), 0o600); err != nil {
		return err
	}
	if host, herr := hasFleetYAML(); tok == "" || host || herr != nil {
		return nil
	}
	aside := legacyTokenFile() + ".migrated"
	if _, err := os.Lstat(aside); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(legacyTokenFile(), aside)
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
	return filepath.Join(dir, "fleet-last"), nil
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

// runsHere is which saved fleet's fleetd is on this machine, "" for none.
func runsHere(all []savedFleet, self tailnet.Peer, lookup bool) string {
	for _, f := range all {
		if urlIsHere(f.URL, self, lookup) {
			return "tailnet " + f.Tailnet + "'s fleetd, " + f.URL
		}
	}
	return ""
}

func refusedHere(why string) error {
	return fmt.Errorf("this machine is a fleet host (%s): switching its Tailscale account would cut fleetd off from its agents and users; switch on the machine you work from", why)
}

// switchRefusal is why this machine may not switch fleets; nil when it may.
func switchRefusal(all []savedFleet) error {
	if why := fleetHost(); why != "" {
		return refusedHere(why)
	}
	var self tailnet.Peer
	if st, err := currentTailnet(false); err == nil {
		self = st.Self
	}
	if why := runsHere(all, self, true); why != "" {
		return refusedHere(why)
	}
	switch len(all) {
	case 0:
		return errors.New("no fleets saved: fleetctl connect http://<fleetd host>:7878 saves one")
	case 1:
		return fmt.Errorf("only one fleet is saved (%s): nothing to switch to; on the other tailnet, fleetctl connect http://<fleetd host>:7878 saves it", all[0].Tailnet)
	}
	return nil
}

// findFleet is the fleet q names: by tailnet, else label, else host.
func findFleet(all []savedFleet, q string) (savedFleet, error) {
	for _, name := range []func(savedFleet) string{
		func(f savedFleet) string { return f.Tailnet },
		func(f savedFleet) string { return f.Label },
		func(f savedFleet) string { return f.Host },
	} {
		var got []savedFleet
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
			return savedFleet{}, fmt.Errorf("%q is several fleets (%s): name its tailnet", q, strings.Join(tns, ", "))
		}
	}
	return savedFleet{}, fmt.Errorf("no saved fleet is %q: fleetctl fleets lists them", q)
}

// tailscaleCLI is the tailscale command: FLEETCTL_TAILSCALE_CLI names it
// ("off" none); unset, tailnet.FindCLI looks.
func tailscaleCLI() (string, error) {
	switch v := os.Getenv("FLEETCTL_TAILSCALE_CLI"); v {
	case "off":
		return "", tailnet.ErrNoCLI
	case "":
		return tailnet.FindCLI()
	default:
		return v, nil
	}
}

// cliName is cli as a person would type it.
func cliName(cli string) string {
	if p, err := exec.LookPath("tailscale"); err == nil && p == cli {
		return "tailscale"
	}
	return cli
}

// matchProfile is the Tailscale account to switch to for f: the one it was
// last seen on (byID), else the one that shows its tailnet.
func matchProfile(ps []tailnet.Profile, f savedFleet, cmd string) (p tailnet.Profile, byID bool, err error) {
	var on []tailnet.Profile
	var here, lists []string
	for _, p := range ps {
		if f.Profile != "" && p.ID == f.Profile {
			return p, true, nil
		}
		if p.On(f.Tailnet) {
			on, here = append(on, p), append(here, p.ID+" "+p.Account)
		}
		lists = append(lists, p.ID+" "+p.Tailnet)
	}
	switch {
	case len(on) == 1:
		return on[0], false, nil
	case len(on) > 1:
		return tailnet.Profile{}, false, fmt.Errorf("several Tailscale accounts here are on tailnet %s (%s): run %s switch <ID> with the one you want", f.Tailnet, strings.Join(here, ", "), cmd)
	case len(lists) == 0:
		lists = []string{"none"}
	}
	return tailnet.Profile{}, false, fmt.Errorf("no Tailscale account here shows tailnet %s (it lists %s): run %s switch <ID> of its account, or %s login to add it; fleetctl remembers the account once you are on it",
		f.Tailnet, strings.Join(lists, ", "), cmd, cmd)
}

// How long a switch waits for the new fleet, how often it looks, and how long one tailscale run may take.
var (
	switchWait = 30 * time.Second
	switchPoll = 250 * time.Millisecond
	cliWait    = 15 * time.Second
)

// fleetAt is where fleetctl is now: a tailnet and its fleetd, "" for what is not known.
type fleetAt func(ctx context.Context) (tailnet, base string)

// tailscaledAt is the tailnet tailscaled says, and the fleet saved for it.
func tailscaledAt(ts tailnet.Statuser) fleetAt {
	return func(ctx context.Context) (string, string) {
		st, err := upStatus(ctx, ts, false)
		if err != nil {
			return "", ""
		}
		f, _ := fleetOn(st.Tailnet)
		return st.Tailnet, f.URL
	}
}

// Where a switch ended up instead.
var (
	errNotMoved  = errors.New("Tailscale did not move")
	errElsewhere = errors.New("Tailscale moved elsewhere")
)

type switchError struct {
	kind error
	msg  string
}

func (e *switchError) Error() string { return e.msg }
func (e *switchError) Unwrap() error { return e.kind }

// awaitFleet waits until fleetctl is on to, from from, and its fleetd says who this is.
func awaitFleet(ctx context.Context, to savedFleet, from string, at fleetAt) (whoAnswer, error) {
	wctx, cancel := context.WithTimeout(ctx, switchWait)
	defer cancel()
	on, last := "", errors.New("no answer")
	for {
		tn, base := at(wctx)
		if wctx.Err() == nil {
			on = tn
		}
		switch {
		case tn == to.Tailnet && base != "":
			pctx, stop := context.WithTimeout(wctx, 3*time.Second)
			who, err := probeWhoami(pctx, base)
			stop()
			if err == nil {
				return who, nil
			}
			if wctx.Err() == nil {
				last = err
			}
		case tn == "" || tn == to.Tailnet || tn == from:
		default:
			return whoAnswer{}, &switchError{errElsewhere, fmt.Sprintf("Tailscale moved to tailnet %s, not %s: something else switched it; fleetctl follows where it is", tn, to.Tailnet)}
		}
		select {
		case <-time.After(switchPoll):
			continue
		case <-wctx.Done():
		}
		switch {
		case ctx.Err() != nil:
			return whoAnswer{}, ctx.Err()
		case on == to.Tailnet:
			return whoAnswer{}, fmt.Errorf("on tailnet %s, but its fleetd (%s) did not answer in %s: %w", to.Tailnet, to.URL, switchWait, last)
		}
		where := "it is not up"
		if on != "" {
			where = "it is on " + on
		}
		return whoAnswer{}, &switchError{errNotMoved, fmt.Sprintf("Tailscale did not move to tailnet %s in %s (%s)", to.Tailnet, switchWait, where)}
	}
}

// accounts is Tailscale's, through tailscaled itself or the tailscale command.
type accounts struct {
	api *tailnet.Local // nil: the command alone
	cli string         // "" when there is none
	cmd string         // the command as a person would type it
	ps  []tailnet.Profile
}

// listAccounts asks tailscaled, which knows each account's tailnet by all its names, else the command.
func listAccounts(ctx context.Context, ts tailnet.Statuser, to string) (accounts, error) {
	a := accounts{cmd: "tailscale"}
	cli, cerr := tailscaleCLI()
	if cerr == nil {
		a.cli, a.cmd = cli, cliName(cli)
	}
	ctx, cancel := context.WithTimeout(ctx, cliWait)
	defer cancel()
	var err error
	if l, ok := ts.(*tailnet.Local); ok {
		if a.ps, err = l.Profiles(ctx); err == nil {
			a.api = l
			return a, nil
		}
	}
	if cerr != nil {
		return a, fmt.Errorf("no tailscale command here: pick tailnet %s in the Tailscale app's account menu (fleetctl follows), or install the CLI and run tailscale switch --list", to)
	}
	if a.ps, err = tailnet.Profiles(ctx, cli); err != nil {
		return a, fmt.Errorf("could not list Tailscale's accounts (%w): run %s switch --list, then %s switch <ID> of tailnet %s's row", err, a.cmd, a.cmd, to)
	}
	return a, nil
}

func (a accounts) use(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, cliWait)
	defer cancel()
	if a.api != nil {
		err := a.api.SwitchProfile(ctx, id)
		if err == nil || a.cli == "" {
			return err
		}
	}
	return tailnet.Switch(ctx, a.cli, id)
}

// onNow is the tailnet ts says this machine is on, "" when it does not.
func onNow(ctx context.Context, ts tailnet.Statuser) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := upStatus(ctx, ts, false)
	if err != nil {
		return ""
	}
	return st.Tailnet
}

// switchFleet asks Tailscale to move to to's account, and waits until at is
// there and its fleetd answers. fence, when not nil, runs just before the
// move: it stops all that is sent to the old fleet. Its error says what to run.
func switchFleet(ctx context.Context, ts tailnet.Statuser, to savedFleet, at fleetAt, fence func()) (whoAnswer, error) {
	from := onNow(ctx, ts)
	if from == to.Tailnet {
		return awaitFleet(ctx, to, from, at)
	}
	acc, err := listAccounts(ctx, ts, to.Tailnet)
	if err != nil {
		return whoAnswer{}, err
	}
	if from != "" && onNow(ctx, ts) == from { // else the account in use may be another tailnet's
		for _, p := range acc.ps {
			if f, ok := fleetOn(from); ok && p.Current && p.ID != f.Profile {
				_ = editFleet(from, func(f *savedFleet) { f.Profile = p.ID })
			}
		}
	}
	p, byID, err := matchProfile(acc.ps, to, acc.cmd)
	if err != nil {
		return whoAnswer{}, err
	}
	if fence != nil {
		fence()
	}
	if err := acc.use(ctx, p.ID); err != nil {
		return whoAnswer{}, fmt.Errorf("tailscale switch failed (%w): run %s switch %s", err, acc.cmd, p.ID)
	}
	who, err := awaitFleet(ctx, to, from, at)
	if byID && (errors.Is(err, errElsewhere) || errors.Is(err, errNotMoved)) {
		_ = editFleet(to.Tailnet, func(f *savedFleet) { f.Profile = "" })
	}
	if errors.Is(err, errNotMoved) {
		return who, fmt.Errorf("%w: run %s switch %s, or pick it in the Tailscale app", err, acc.cmd, p.ID)
	}
	if err != nil {
		return who, err
	}
	saveLast(to.Tailnet)
	return who, editFleet(to.Tailnet, func(f *savedFleet) { f.Profile, f.Reached = p.ID, time.Now() })
}

// useFleet is fleets use <fleet>.
func useFleet(q string) error {
	all := loadFleets()
	if err := switchRefusal(all); err != nil {
		return err
	}
	to, err := findFleet(all, q)
	if err != nil {
		return err
	}
	ts, err := tailscaled()
	if err != nil {
		return fmt.Errorf("fleetctl cannot see Tailscale here (%w): pick tailnet %s in the Tailscale app's account menu", err, to.Tailnet)
	}
	if onNow(context.Background(), ts) == to.Tailnet {
		fmt.Printf("already on tailnet %s: fleetd %s\n", to.Tailnet, to.Host)
		return nil
	}
	fmt.Fprintf(os.Stderr, "switching Tailscale to tailnet %s…\n", to.Tailnet)
	who, err := switchFleet(context.Background(), ts, to, tailscaledAt(ts), nil)
	if err != nil {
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
	f, err := findFleet(loadFleets(), q)
	if err != nil {
		return err
	}
	label = strings.Join(strings.Fields(label), " ")
	if err := editFleet(f.Tailnet, func(f *savedFleet) { f.Label = label }); err != nil {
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
		dir, err := fleetDir(args[1])
		if err != nil {
			return err
		}
		if l, ok := lastFleet(); ok && l.Tailnet == args[1] {
			saveLast("")
		}
		defer lockFleets()()
		all := loadFleets()
		for i, f := range all {
			if f.Tailnet == args[1] {
				if err := os.RemoveAll(dir); err != nil { // its token must not outlive it
					return err
				}
				if err := saveFleets(append(all[:i:i], all[i+1:]...)); err != nil {
					return err
				}
				fmt.Printf("forgot the fleet on %s (%s), its operator token and TUI choices\n", f.Tailnet, f.URL)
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
		r.Dir, _ = fleetDir(f.Tailnet)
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
	Dir     string `json:"dir"` // its own files: operator.token, the TUI's choices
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
}
