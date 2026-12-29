package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/exthost"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// GroupsEvery is how often customize.yaml is looked at for a change; a
// request looks too, so this bounds only how long an open one outlives it.
const GroupsEvery = time.Second

// Grant is one group a caller is in, by its name in customize.yaml.
type Grant struct {
	Name string
	custom.Group
}

// BrokenGrace is how long the last good groups hold once the file broke.
const BrokenGrace = 10 * time.Minute

// GroupsSettle is how long a changed file must stay as it is before it counts.
const GroupsSettle = 200 * time.Millisecond

// settleMost is how many times that a file may go on changing: then it counts as it is, 2 s for GroupsSettle.
const settleMost = 10

// errEmpty is what is wrong with a file that says nothing: an editor that was
// stopped leaves one, so whoever means it has to write it.
var errEmpty = errors.New("the file is empty; to take all access away write groups: {}")

// Groups are customize.yaml's groups, as the file says now. A file that is
// gone or cannot be read is no groups, and so is an empty one at the start.
// One that was emptied, or is broken (it does not
// parse, or fails a check) is refused and the last good one stays, for a typo
// must not lock everybody out; but a right taken away must not live on through
// that typo either: who no longer stands in the broken text has none at once,
// and after BrokenGrace nobody has, until it is good again.
type Groups struct {
	Path string
	Log  func(format string, args ...any)
	// WideMemory and Boundary are fleet.yaml's memory.wide and memory.boundary.
	// A file whose memory rights do not fit them counts without those rights
	// (custom.Config.MemoryFault): nothing else of it is lost.
	WideMemory bool
	Boundary   string
	// Fits, when set, is what of a file that parses does not fit the fleet.
	Fits func(custom.Config) error
	// Tell, when set, is called with what Log says of a file that broke, or is good again.
	Tell func(text string)
	// Moved is called when the groups changed, once what they are now can be read.
	Moved func()
	// Settle, when set, is GroupsSettle. A file that is saved in place is empty
	// or cut short for a moment, and what is cut off can be a limit.
	Settle time.Duration
	// CheckUser, when set, is why no session may run as an OS user. A group has
	// no rights until its user passed, and none once it does not.
	CheckUser func(ctx context.Context, user string) error
	// Tailnet, when set, is who has a device on the tailnet that fleetd's machine sees: the people of a group's domain.
	Tailnet func(ctx context.Context) ([]tailnet.Who, error)
	// Shut, when set, says that a device has no group's rights, whoever is signed in on it.
	Shut func(w tailnet.Who) bool

	mu      sync.Mutex
	seen    bool
	last    string // the file as last read, or why it could not be
	next    string // a change of it that has not settled
	nextAt  time.Time
	since   time.Time // when the file was first seen to be another than last
	bad     bool
	broke   time.Time               // when it broke
	why     string                  // what is wrong with it
	noMem   string                  // why the good one's memory rights do not count
	read    bool                    // there was a file once
	lost    bool                    // it is gone, or could not be read, and says nothing since
	quiet   time.Time               // when the first read has settled
	turn    int                     // counts what the groups were
	over    bool                    // BrokenGrace is over
	good    custom.Config           // the last good file
	file    map[string]custom.Group // what counts of it
	groups  map[string]custom.Group // those of them that may be used
	users   map[string]error        // each user's last check
	checked int                     // counts the checks started, for the last to win
	clock   func() time.Time        // time.Now; the tests' own
}

// usersEvery is how often the groups' users are checked again.
const usersEvery = 10 * time.Minute

// Run looks for a change every GroupsEvery, for the requests that are open.
func (g *Groups) Run(ctx context.Context) {
	t := time.NewTicker(GroupsEvery)
	defer t.Stop()
	for checked := time.Now(); ; {
		g.now()
		if time.Since(checked) > usersEvery {
			g.mu.Lock()
			g.checkUsers()
			g.mu.Unlock()
			checked = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// now is the groups that count, the file read again only when its bytes changed.
func (g *Groups) now() map[string]custom.Group {
	b, err := os.ReadFile(g.Path)
	is, broken := "file:"+string(b), error(nil)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		is, b, err = "absent", nil, nil
	case err != nil:
		is = "error:" + err.Error()
	}
	g.mu.Lock()
	clock := g.clock
	if clock == nil {
		clock = time.Now
	}
	ends := g.bad && !g.over && clock().Sub(g.broke) >= BrokenGrace
	if g.seen && !g.settled(is, clock()) {
		is = g.last
	}
	if g.seen && g.last == is && !ends {
		defer g.mu.Unlock()
		return g.groups
	}
	first := !g.seen
	was := g.bad
	var said string
	switch {
	case ends && g.last == is:
		g.over, g.file = true, nil
		said = fmt.Sprintf("customize.yaml has been broken for %s: no group has access until this is fixed (fleetctl access check): %s", BrokenGrace, g.why)
	case err != nil:
		g.good, g.file, g.bad, g.over, g.broke, g.why = custom.Config{}, nil, true, true, clock(), err.Error()
		g.lost = true
		said = "no group has access and nobody has memory until this is fixed (fleetctl access check): " + g.why
	default:
		var c custom.Config
		c, broken = g.parse(b)
		if broken == nil && is != "absent" {
			broken = g.emptied(c)
		}
		if broken == nil {
			had := g.noMem
			g.noMem = ""
			lost := g.lost
			g.lost = is == "absent" && g.read || is != "absent" && c.Empty() && (lost || was)
			if g.lost && !lost && g.Log != nil {
				g.Log("%s", lostFile)
			}
			if fault := c.MemoryFault(g.Boundary, g.WideMemory); fault != nil {
				g.noMem, c = fault.Error(), c.WithoutMemory()
			}
			g.good, g.file, g.bad, g.over, g.why = c, c.Groups, false, false, ""
			if g.noMem != "" {
				said = g.memoryOff()
			} else if was || had != "" {
				said = g.Path + " is good again: its groups have their access"
			}
			if w := c.Warnings(); len(w) > 0 && g.Log != nil {
				g.Log("%s: warning: %s", g.Path, strings.Join(w, "; "))
			}
			break
		}
		if !was {
			g.broke, g.over = clock(), first // after a start there is no last good one
		}
		g.bad, g.why = true, broken.Error()
		g.over = g.over || ends
		if g.over {
			g.file = nil
			said = "no group has access and nobody has memory until this is fixed (fleetctl access check): " + g.why
		} else {
			if !errors.Is(broken, errEmpty) { // an empty one names nobody, and gives nobody back what a broken one took
				g.file = stillNamed(g.good.Groups, string(b))
			}
			said = fmt.Sprintf("this change is refused, and the last good groups hold until %s, but for whoever is no longer named in it; then no group has access until it is fixed. Nobody has memory until then (fleetctl access check): %s",
				g.broke.Add(BrokenGrace).Format("15:04:05"), g.why)
		}
	}
	if first {
		g.quiet = clock().Add(g.Settle)
	}
	g.seen, g.last, g.read = true, is, g.read || is != "absent"
	g.turn++
	g.checkUsers()
	groups := g.usable()
	g.mu.Unlock()
	if said != "" {
		if g.Log != nil {
			g.Log("%s", said)
		}
		if g.Tell != nil {
			g.Tell(said)
		}
	}
	if !first && g.Moved != nil {
		g.Moved()
	}
	return groups
}

// settled says whether the file has been what it is now for long enough, or has
// gone on changing for too long. It is looked at again when it could be. g.mu is held.
func (g *Groups) settled(is string, now time.Time) bool {
	if is == g.last || g.Settle == 0 {
		g.next, g.nextAt, g.since = "", time.Time{}, time.Time{}
		return true
	}
	if g.since.IsZero() {
		g.since = now
	}
	if g.nextAt.IsZero() || g.next != is {
		g.next, g.nextAt = is, now
		time.AfterFunc(g.Settle, func() { g.now() })
	}
	if now.Sub(g.nextAt) < g.Settle && now.Sub(g.since) < settleMost*g.Settle {
		return false
	}
	g.since = time.Time{} // the next change begins its own
	return true
}

// lostFile is what is wrong with a file that was there.
const lostFile = "customize.yaml is gone or says nothing any more: no group has access, and nobody has memory until it is back (groups: {} says that there are no groups)"

var (
	errMemoryOff = errors.New("the fleet's customize.yaml is broken or gone, and nobody has memory until its operator has put it right")
	errSettles   = errors.New("the fleet's customize.yaml is being changed just now. Try again in a moment")
)

// memory is why nobody has memory now, an admin neither: a file that is bad, or
// is being changed, does not say who else may read a session. turn is another
// one once the groups are. Each way to memory goes through it, by reach or
// SharedAsker at its start and by asker at its end.
func (g *Groups) memory() (turn int, err error) {
	g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	clock := g.clock
	if clock == nil {
		clock = time.Now
	}
	switch {
	case g.bad || g.over || g.lost || g.noMem != "":
		return g.turn, errMemoryOff
	case !g.since.IsZero() || clock().Before(g.quiet):
		return g.turn, errSettles
	}
	for _, gr := range g.file { // whom it names is not known to have a right before its user was checked
		if _, ok := g.users[gr.User]; gr.User != "" && g.CheckUser != nil && !ok {
			return g.turn, errSettles
		}
	}
	return g.turn, nil
}

// named are all groups of the file, those too whose OS user did not pass its
// check: they have no right now, and read what is there once it passes. So
// whoever asks who reads something goes by these.
func (g *Groups) named() map[string]custom.Group {
	g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.file)
}

// memoryCalm waits a moment for a change of the file to settle. It goes before
// anything is read of the groups: what was read before a change is not used.
func (g *Groups) memoryCalm() {
	for end := time.Now().Add(memoryWait); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, err := g.memory(); err != errSettles {
			return
		}
	}
}

// memoryOff says that the memory rights of the file do not count.
func (g *Groups) memoryOff() string {
	return "customize.yaml: nobody has memory until this is fixed, and all else of the file counts (fleetctl access check): " + g.noMem
}

// parse is a file's text, with every check that takes all rights away.
func (g *Groups) parse(b []byte) (custom.Config, error) {
	c, err := custom.Parse(g.Path, b)
	if err == nil && g.Fits != nil {
		if err = g.Fits(c); err != nil {
			err = fmt.Errorf("%s: %w", g.Path, err)
		}
	}
	return c, err
}

// emptied refuses a file that says nothing where the last good one has groups. g.mu is held.
func (g *Groups) emptied(c custom.Config) error {
	if c.Empty() && len(g.good.Groups) > 0 {
		return fmt.Errorf("%s: %w", g.Path, errEmpty)
	}
	return nil
}

// check is what is wrong with a text, were it the file's.
func (g *Groups) check(text string) (warnings []string, err error) {
	c, err := g.parse([]byte(text))
	if err == nil {
		if err = c.MemoryFault(g.Boundary, g.WideMemory); err != nil {
			err = fmt.Errorf("%s: %w", g.Path, err)
		}
	}
	if err == nil { // no reason for the groups to lose their rights, so not in parse
		if err = exthost.Check(c); err != nil {
			err = fmt.Errorf("%s: %w", g.Path, err)
		}
	}
	if err == nil {
		g.now()
		g.mu.Lock()
		err = g.emptied(c)
		g.mu.Unlock()
	}
	return c.Warnings(), err
}

// Warning is what an admin must know of a broken file, "" while it is good.
func (g *Groups) Warning() string {
	if g == nil {
		return ""
	}
	g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	clock := g.clock
	if clock == nil {
		clock = time.Now
	}
	switch {
	case !g.bad && g.noMem != "":
		return g.memoryOff()
	case !g.bad && g.lost:
		return lostFile
	case !g.bad:
		return ""
	case g.over:
		return "customize.yaml is broken, and no group has access and nobody has memory until it is fixed: " + g.why
	}
	return fmt.Sprintf("customize.yaml is broken: the last good groups hold for %s more, then no group has access. Nobody has memory until it is fixed: %s",
		max(0, BrokenGrace-clock().Sub(g.broke)).Round(time.Second), g.why)
}

// Config is the file as it counts now: its groups are those that have rights.
func (g *Groups) Config() custom.Config {
	groups := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.good
	c.Groups = groups
	return c
}

// stillNamed is groups without the people and devices that a broken file no
// longer names, comments not counted.
func stillNamed(groups map[string]custom.Group, text string) map[string]custom.Group {
	named := map[string]bool{}
	for l := range strings.Lines(text) {
		if i := strings.IndexByte(l, '#'); i >= 0 {
			l = l[:i] // a # in quotes too: a login has none
		}
		for _, w := range strings.FieldsFunc(l, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r > 127 || strings.ContainsRune("@.+-_%=~", r))
		}) {
			named[strings.ToLower(w)] = true
		}
	}
	gone := func(s string) bool { return !named[strings.ToLower(s)] }
	out := map[string]custom.Group{}
	for name, gr := range groups {
		gr.Logins = slices.DeleteFunc(slices.Clone(gr.Logins), gone)
		gr.Devices = slices.DeleteFunc(slices.Clone(gr.Devices), gone)
		if gr.Domain != "" && gone(gr.Domain) {
			gr.Domain = ""
		}
		if len(gr.Logins)+len(gr.Devices) > 0 || gr.Domain != "" {
			out[name] = gr
		}
	}
	return out
}

// usable sets and returns the groups that may be used. g.mu is held.
func (g *Groups) usable() map[string]custom.Group {
	g.groups = nil
	for name, gr := range g.file {
		if gr.User != "" && g.CheckUser != nil {
			if err, ok := g.users[gr.User]; !ok || err != nil {
				continue
			}
		}
		if g.groups == nil {
			g.groups = map[string]custom.Group{}
		}
		g.groups[name] = gr
	}
	return g.groups
}

// checkUsers has each group's user checked in the background, which takes a
// sudo or more; one that passed before keeps that until it is known. g.mu is held.
func (g *Groups) checkUsers() {
	users := map[string]error{}
	for _, gr := range g.file {
		if gr.User != "" {
			users[gr.User] = nil
		}
	}
	g.checked++
	for u := range g.users { // a user no group has now is checked anew if one has it again
		if _, ok := users[u]; !ok {
			delete(g.users, u)
		}
	}
	if g.CheckUser == nil || len(users) == 0 {
		return
	}
	turn, had := g.checked, maps.Clone(g.users)
	go func() {
		for u := range users {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			users[u] = g.CheckUser(ctx, u)
			cancel()
			if err := users[u]; err != nil && g.Log != nil && (had[u] == nil || had[u].Error() != err.Error()) {
				g.Log("no group whose sessions run as %s has access until this is fixed: %v", u, err)
			}
		}
		g.mu.Lock()
		if turn != g.checked {
			g.mu.Unlock()
			return
		}
		was := g.groups
		g.users = users
		same := reflect.DeepEqual(was, g.usable())
		if !same {
			g.turn++
		}
		g.mu.Unlock()
		if !same && g.Moved != nil {
			g.Moved()
		}
	}()
}

// OrphanGrace is how long after its person left its groups a session is
// ended: a file that is being saved can be empty for a moment.
const OrphanGrace = time.Minute

// EndOrphans ends the chat sessions whose person is in none of the groups
// they were made by any more, until ctx ends. An admin's are never ended.
func (g *Groups) EndOrphans(ctx context.Context, d ChatDesk) {
	since := map[string]time.Time{}
	t := time.NewTicker(OrphanGrace / 4)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.endOrphans(ctx, d, since, time.Now())
	}
}

// endOrphans is one look; since is when each session was first seen without its person's right.
func (g *Groups) endOrphans(ctx context.Context, d ChatDesk, since map[string]time.Time, now time.Time) {
	g.now()
	g.mu.Lock()
	file, bad := g.file, g.bad
	g.mu.Unlock()
	if bad { // it says nothing about anyone
		clear(since)
		return
	}
	l, err := d.Changes(ctx, "", 0)
	if err != nil {
		return
	}
	orphans := map[string]bool{}
	for _, s := range l.Sessions {
		if s.Owner == "" || len(s.Groups) == 0 || slices.ContainsFunc(s.Groups, func(name string) bool {
			gr, ok := file[name]
			return ok && isIn(gr, s.Owner, s.OwnerDevice)
		}) {
			continue
		}
		orphans[s.Name] = true
		if since[s.Name].IsZero() {
			since[s.Name] = now
		}
		if now.Sub(since[s.Name]) < OrphanGrace {
			continue
		}
		did := "ended"
		if err := d.End(ctx, s.Name); err != nil {
			did = "not ended: " + err.Error()
		}
		if g.Log != nil {
			g.Log("chat: session %s of %q, who is in none of its groups any more (%s): %s", s.Name, s.Owner, strings.Join(s.Groups, ", "), did)
		}
	}
	for name := range since {
		if !orphans[name] {
			delete(since, name)
		}
	}
}

// isIn says a login, or the device by its StableID, is in gr.
func isIn(gr custom.Group, login, device string) bool {
	return slices.ContainsFunc(gr.Logins, func(l string) bool { return strings.EqualFold(l, login) }) ||
		device != "" && slices.Contains(gr.Devices, device) || custom.OfDomain(login, gr.Domain)
}

// Of is the groups w is in, by name: by login or its domain, or by the
// device's StableID; never by a device's name. A device shared from another
// tailnet is of no domain: that tailnet's admins, not this one's, say whose it is.
func (g *Groups) Of(w tailnet.Who) []Grant {
	if g == nil || w.Login == "" || g.Shut != nil && g.Shut(w) {
		return nil
	}
	var out []Grant
	for name, gr := range g.now() {
		if w.Shared {
			gr.Domain = ""
		}
		if isIn(gr, w.Login, w.StableID) {
			out = append(out, Grant{Name: name, Group: gr})
		}
	}
	slices.SortFunc(out, func(a, b Grant) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func grantsOf(groups []*Groups, w tailnet.Who) []Grant {
	var out []Grant
	for _, g := range groups {
		out = append(out, g.Of(w)...)
	}
	return out
}
