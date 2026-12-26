package fleetctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// Following the tailnet: how often tailscaled is asked, how often a tailnet
// with no fleetd is searched again, and how long a watch waits for one
// before it says so again.
var (
	followEvery  = 2 * time.Second
	researchNone = 15 * time.Second
	noneWait     = 20 * time.Second
)

// follower keeps the TUI on the fleet of the tailnet this machine is on:
// when the tailnet changes, it moves to that tailnet's fleetd, and every
// watch in flight starts over there.
type follower struct {
	ts  tailnet.Statuser
	say io.Writer // where discovery speaks; nil in the TUI

	mu      sync.Mutex
	c       *client
	host    string        // fleetd's peer
	path    string        // how traffic flows to fleetd
	none    error         // the tailnet has no fleetd
	looked  time.Time     // when discovery last ran for none
	gen     chan struct{} // closed when the fleet changes
	watched chan struct{} // the gen the last watch answered from
	told    chan struct{} // the gen whose none a watch has said
	notice  string        // a switch, until the TUI takes it
	paused  bool          // Tailscale is being switched: c has no base, and nothing is sent
}

func newFollower(ts tailnet.Statuser, c *client, host string) *follower {
	f := &follower{ts: ts, c: c, host: host, gen: make(chan struct{})}
	f.watched = f.gen
	return f
}

// run polls tailscaled until ctx ends.
func (f *follower) run(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		f.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// poll reads the tailnet once, and moves to its fleet when it changed.
func (f *follower) poll(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, followEvery)
	st, err := upStatus(pctx, f.ts, true)
	cancel()
	if err != nil {
		return // Tailscale down or switching: requests fail, and say so
	}
	f.mu.Lock()
	cur, none, looked, paused := f.c, f.none, f.looked, f.paused
	f.mu.Unlock()
	same := st.Tailnet == cur.tailnet
	if same && paused {
		return // not moved yet
	}
	if same && (cur.base != "" || none != nil && time.Since(looked) < researchNone) {
		f.mu.Lock()
		f.path = pathTo(st, cur.base, f.host)
		f.mu.Unlock()
		return
	}
	nf, err := fleetFor(st, f.say, false)
	next := *cur
	next.tailnet, next.looked = st.Tailnet, false
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c != cur {
		return // a switch began meanwhile: st may be old
	}
	f.looked, f.paused = time.Now(), false
	if err != nil {
		next.base = "" // the old fleet's is not this tailnet's
		if f.none == nil || f.c.tailnet != st.Tailnet {
			f.notice = fmt.Sprintf("now on tailnet %s, which has no fleetd for this device", st.Tailnet)
			f.c, f.none = &next, err
			f.changed()
		}
		return
	}
	next.base, next.host, next.reached = nf.URL, nf.Host, nf.Reached
	f.c, f.none, f.host, f.path = &next, nil, nf.Host, pathTo(st, nf.URL, nf.Host)
	if !same || none != nil {
		f.notice = fmt.Sprintf("now on tailnet %s: fleetd %s", st.Tailnet, nf.Host)
	}
	saveLast(st.Tailnet)
	f.changed()
}

// pause stops all that is sent to the followed fleet, until poll lands on another or resume.
func (f *follower) pause() {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := *f.c
	next.base = ""
	f.c, f.none, f.path, f.paused = &next, nil, "", true
	f.changed()
}

// resume ends a pause: the fleet of the tailnet Tailscale is on now is followed again.
func (f *follower) resume(ctx context.Context) {
	f.mu.Lock()
	f.paused = false
	f.mu.Unlock()
	f.poll(ctx)
}

// waiting: c has no base because Tailscale is being switched, not for want of a fleetd.
func (f *follower) waiting(c *client) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c == c && c.base == "" && f.none == nil
}

// tell puts s in the TUI, as a switch's notice is.
func (f *follower) tell(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notice = s
}

// changed ends the current gen; the caller holds mu.
func (f *follower) changed() {
	close(f.gen)
	f.gen = make(chan struct{})
}

// pathTo is how traffic flows to the peer base is on (or, by name, host).
func pathTo(st *tailnet.Status, base, host string) string {
	if u, err := url.Parse(base); err == nil {
		if p, ok := st.Find(u.Hostname()); ok {
			return p.Path()
		}
	}
	if p, ok := st.Find(host); ok && host != "" {
		return p.Path()
	}
	return ""
}

// takeNotice is the last switch's notice, once.
func (f *follower) takeNotice() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.notice
	f.notice = ""
	return n
}

func (f *follower) client() *client {
	c, _ := f.current()
	return c
}

// current is the client and the gen it belongs to.
func (f *follower) current() (*client, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c, f.gen
}

// tuiFleets is tui.Fleets over the follower: it asks Tailscale to switch, and only the follower moves.
type tuiFleets struct{ f *follower }

func (t tuiFleets) Changed() <-chan struct{} {
	_, gen := t.f.current()
	return gen
}

func (t tuiFleets) State() (desk, files string) { return statePaths(t.f.client().tailnet) }

func (t tuiFleets) List() []tui.FleetChoice {
	all := loadFleets()
	if fleetHost() != "" || runsHere(all, tailnet.Peer{}, false) != "" {
		return nil
	}
	on := t.f.client().tailnet
	var out []tui.FleetChoice
	for _, f := range all {
		out = append(out, tui.FleetChoice{Tailnet: f.Tailnet, Label: f.Label, Host: f.Host, Reached: f.Reached, Current: f.Tailnet == on})
	}
	return out
}

func (t tuiFleets) Switch(ctx context.Context, tn string) error {
	all := loadFleets()
	if err := switchRefusal(all); err != nil {
		return err
	}
	to, err := findFleet(all, tn)
	if err != nil {
		return err
	}
	defer t.f.resume(ctx)
	_, err = switchFleet(ctx, t.f.ts, to, func(ctx context.Context) (string, string) {
		on, c := onNow(ctx, t.f.ts), t.f.client()
		if c.tailnet != on {
			return on, "" // the follower is not there yet
		}
		return on, c.base
	}, t.f.pause)
	return err
}

// header is the fleet in the TUI's header: its tailnet, host and path.
func (f *follower) header() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.c.tailnet
	if f.none != nil {
		return s + " · no fleetd"
	}
	s += " · " + f.host
	if f.path != "" {
		s += " · " + f.path
	}
	return s
}

// watch is a.Watch on the followed fleet: a watch in flight when the fleet
// changes starts over on the new one from nothing, so every view reloads.
func (f *follower) watch(ctx context.Context, since uint64, w func(context.Context, uint64) (*fleetapi.Snapshot, error)) (*fleetapi.Snapshot, error) {
	for {
		f.mu.Lock()
		gen, none, waiting := f.gen, f.none, f.none == nil && f.c.base == ""
		if gen != f.watched {
			since = 0
		}
		said := f.told == gen
		f.told = gen
		f.mu.Unlock()
		if waiting {
			none, said = errors.New("waiting for Tailscale to say which tailnet this is"), true
		}
		if none != nil {
			if !said {
				return nil, none
			}
			select {
			case <-gen:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(noneWait):
				return nil, none
			}
		}
		wctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-gen:
				cancel()
			case <-wctx.Done():
			}
		}()
		s, err := w(wctx, since)
		cancel()
		select {
		case <-gen:
			continue
		default:
		}
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		f.watched = gen
		f.mu.Unlock()
		return s, nil
	}
}
