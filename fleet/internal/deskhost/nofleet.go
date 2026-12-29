//go:build unix

// Package deskhost serves the desk of one machine without a fleet: the
// sessions of internal/desk behind the API of internal/server, with only the
// routes of a desk (server.DeskOnly). There are no agents, no projects and no
// fleet.yaml. It is what `fleetdesk host` runs.
package deskhost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/access"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/term"
)

const (
	// OpDeny is an AccessChange of a desk host's: the device is shut out,
	// its owner's own too, until it is allowed (fleetapi.AccessAdmin).
	OpDeny = "deny"
	// RoleDenied is such a device's in the AccessList.
	RoleDenied fleetapi.Role = "denied"
	// ByOwner is TaggedBy of a device that nobody allowed: it is the owner's (owner.go).
	ByOwner = "same login as this machine"
)

const (
	kindAccess  = "access.used" // the log's event, as fleetd's
	maxLog      = 5000
	knocksEvery = time.Minute // how often one of the owner's devices is written down
)

// noFleet is what the desk's routes need of a fleet, where there is none. The
// Ops in it is nil: server.DeskOnly leaves out every route that would ask it.
type noFleet struct {
	server.Ops
	db    *ledger.DB
	log   func(format string, args ...any)
	owner *owner // nil: each device is allowed by name
	// peers are the tailnet's devices, for one that never called here.
	peers func(ctx context.Context) ([]tailnet.Peer, error)

	mu      sync.Mutex
	changed chan struct{}
	noted   map[string]time.Time // the owner's devices, by StableID
}

func (f *noFleet) IsWorker(string) bool { return false }
func (f *noFleet) Sandbox(string) bool  { return false }

func (f *noFleet) Terminal(string) (term.Target, bool) { return term.Target{}, false }

func (f *noFleet) KarmaxOff() error { return errors.New("a desk host has no KARMAX") }

func (f *noFleet) RecordTerm(e term.Event) {
	f.log("terminal: %s %s %s %s %s", e.Who, e.Phase, e.Mode, e.Worker, e.How)
}

// RightsChanged is closed at the next change of anybody's rights.
func (f *noFleet) RightsChanged() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	return f.changed
}

func (f *noFleet) rightsMoved() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
}

// ResolveDevice is who a tailnet caller is: role "" is nobody. A denied
// device comes first, by its id, whoever is signed in on it now; then one
// that was allowed; then the owner's rule.
func (f *noFleet) ResolveDevice(w tailnet.Who, now time.Time) (fleetapi.Device, error) {
	if w.StableID == "" {
		return fleetapi.Device{}, nil
	}
	d, ok, err := f.db.Device(w.StableID)
	if err != nil || ok && d.Role == RoleDenied {
		return fleetapi.Device{}, err
	}
	if d, err = access.Resolve(f.db, w); err != nil {
		return fleetapi.Device{}, err
	}
	if d.Role != "" {
		if err := f.db.Seen(d.StableID, now); err != nil {
			f.log("access: %v", err)
		}
		return d, nil
	}
	if !f.owner.owns(w, now) {
		return fleetapi.Device{}, nil
	}
	f.note(w, now)
	return fleetapi.Device{StableID: w.StableID, Name: w.Node, Login: w.Login, Role: fleetapi.RoleAdmin, TaggedBy: ByOwner}, nil
}

// shut says that a device was denied: no group of its person lets it in. An
// access list that cannot be read shuts out everybody.
func (f *noFleet) shut(w tailnet.Who) bool {
	d, ok, err := f.db.Device(w.StableID)
	if err != nil {
		f.log("access: %v", err)
	}
	return err != nil || ok && d.Role == RoleDenied
}

// note writes one of the owner's devices down, so that it is listed and can be denied by its name.
func (f *noFleet) note(w tailnet.Who, now time.Time) {
	f.mu.Lock()
	last, seen := f.noted[w.StableID]
	due := !seen || now.Sub(last) >= knocksEvery
	if due {
		if f.noted == nil {
			f.noted = map[string]time.Time{}
		}
		f.noted[w.StableID] = now
	}
	f.mu.Unlock()
	if due {
		if _, err := f.db.Knock(w, now); err != nil {
			f.log("access: %v", err)
		}
	}
}

// sharedIn follows the login of a refused device that is shared in from
// another tailnet, where it is written down: its login may be the owner's, and
// it is still not one of theirs.
const sharedIn = " (shared in)"

// Knocked records a refused device's request.
func (f *noFleet) Knocked(w tailnet.Who, now time.Time) error {
	as := w
	if w.Shared {
		as.Login += sharedIn
	}
	first, err := f.db.Knock(as, now)
	if err == nil && first {
		f.log("access: %s (%s) asked to use this desk: fleetdesk host allow %s", w.Node, w.Login, w.Node)
	}
	return err
}

// Refusal is what a refused device is told.
func (f *noFleet) Refusal(w tailnet.Who) string {
	name := strings.TrimSuffix(w.Node, ".")
	return fmt.Sprintf("this device (%s, %s) may not use this desk. Its request is recorded.\n"+
		"The owner of the desk lets it in, on the desk's machine, with\n  fleetdesk host allow %s", w.Node, w.Login, name)
}

// AccessList is the devices that are in or shut out, and those that asked.
func (f *noFleet) AccessList() (fleetapi.AccessList, error) {
	l, err := access.List(f.db)
	if err != nil {
		return l, err
	}
	self, asked := f.owner.name(time.Now()), []fleetapi.Knock{}
	for _, k := range l.Knocks {
		if slices.ContainsFunc(l.Devices, func(d fleetapi.Device) bool { return d.StableID == k.StableID }) {
			continue // a denied one that asks again
		}
		if self != "" && k.Login == self {
			l.Devices = append(l.Devices, fleetapi.Device{StableID: k.StableID, Name: k.Name, Login: k.Login, Role: fleetapi.RoleAdmin,
				TaggedAt: k.First, TaggedBy: ByOwner, LastSeen: k.Last})
			continue
		}
		asked = append(asked, k)
	}
	l.Knocks = asked
	return l, nil
}

func (f *noFleet) KnockCount() int {
	l, err := f.AccessList()
	if err != nil {
		return 0
	}
	return len(l.Knocks)
}

// ChangeAccess allows, denies or forgets a device, as `by`.
func (f *noFleet) ChangeAccess(c fleetapi.AccessChange, by string, now time.Time) (fleetapi.AccessList, error) {
	var role fleetapi.Role
	switch c.Op {
	case fleetapi.AccessAdmin:
		role = fleetapi.RoleAdmin
	case OpDeny:
		role = RoleDenied
	case fleetapi.AccessRevoke:
	default:
		return fleetapi.AccessList{}, fmt.Errorf("%w: op %q: want admin, %s or revoke. A desk has no agents to lend", access.ErrBadChange, c.Op, OpDeny)
	}
	d, err := f.find(c.Device)
	if err != nil {
		return fleetapi.AccessList{}, err
	}
	switch {
	case role == "":
		err = f.db.Untag(d.StableID)
	case role == fleetapi.RoleAdmin && d.Login == "":
		return fleetapi.AccessList{}, fmt.Errorf("%w: %s has a Tailscale tag, so it is no person's: it cannot be allowed", access.ErrBadChange, d.Name)
	default:
		d.Role, d.TaggedAt, d.TaggedBy = role, now, by
		err = f.db.Tag(d)
	}
	f.rightsMoved() // after an error too: it may have come after the write
	if err != nil {
		return fleetapi.AccessList{}, err
	}
	f.log("access: %s %s (%s) by %s", c.Op, d.Name, d.StableID, by)
	return f.AccessList()
}

// find is the one device that ref names: its id, its full name or its short
// one, among those known here and the tailnet's. A name that two devices have
// is refused, for an old one keeps its name here when a new one gets it.
func (f *noFleet) find(ref string) (fleetapi.Device, error) {
	none := fleetapi.Device{}
	ref = strings.TrimSuffix(strings.TrimSpace(ref), ".")
	if ref == "" {
		return none, fmt.Errorf("%w: name a device", access.ErrBadChange)
	}
	tagged, err := f.db.Devices()
	if err != nil {
		return none, err
	}
	knocks, err := f.db.Knocks(0)
	if err != nil {
		return none, err
	}
	var all []fleetapi.Device
	add := func(id, name, login string) {
		if id != "" && !slices.ContainsFunc(all, func(d fleetapi.Device) bool { return d.StableID == id }) {
			all = append(all, fleetapi.Device{StableID: id, Name: name, Login: login})
		}
	}
	if f.peers != nil { // first: what a device is called now
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ps, err := f.peers(ctx)
		if err != nil {
			f.log("access: the tailnet's devices could not be read: %v", err)
		}
		for _, p := range ps {
			add(p.ID, cmp.Or(p.DNSName, p.HostName), p.Login)
		}
	}
	for _, d := range tagged {
		add(d.StableID, d.Name, d.Login)
	}
	for _, k := range knocks {
		add(k.StableID, k.Name, strings.TrimSuffix(k.Login, sharedIn))
	}
	for _, is := range []func(d fleetapi.Device) bool{
		func(d fleetapi.Device) bool { return d.StableID == ref },
		func(d fleetapi.Device) bool { return strings.EqualFold(d.Name, ref) },
		func(d fleetapi.Device) bool { return strings.EqualFold(access.Short(d.Name), ref) },
	} {
		var hits []fleetapi.Device
		var names []string
		for _, d := range all {
			if is(d) {
				hits = append(hits, d)
				names = append(names, fmt.Sprintf("%s (%s, id %s)", d.Name, cmp.Or(d.Login, "tagged"), d.StableID))
			}
		}
		switch len(hits) {
		case 0:
			continue
		case 1:
			return hits[0], nil
		}
		return none, fmt.Errorf("%w: %q is %d devices: %s. Name one by its id", access.ErrBadChange, ref, len(hits), strings.Join(names, ", "))
	}
	return none, fmt.Errorf("%w %q: it is not on this tailnet, and never asked here", access.ErrNoDevice, ref)
}

// AccessUsed records what was asked with a group's rights, never what was said in it.
func (f *noFleet) AccessUsed(u fleetapi.AccessUse) {
	d, err := json.Marshal(u)
	if err == nil {
		err = f.db.AddEvent(ledger.Event{At: u.At, Kind: kindAccess, Detail: string(d)})
	}
	if err != nil {
		f.log("access log: %s by %s was not recorded: %v", u.Route, u.Login, err)
	}
}

// AccessLog is the last n such requests, oldest first.
func (f *noFleet) AccessLog(login string, n int) ([]fleetapi.AccessUse, error) {
	if n <= 0 {
		n = 100
	}
	ds, err := f.db.AccessEvents(kindAccess, login, min(n, maxLog))
	out := []fleetapi.AccessUse{}
	for _, d := range ds {
		var u fleetapi.AccessUse
		if json.Unmarshal([]byte(d), &u) == nil {
			out = append(out, u)
		}
	}
	return out, err
}
