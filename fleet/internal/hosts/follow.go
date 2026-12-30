package hosts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Following the tailnet: how often tailscaled is asked, how often a tailnet
// with no fleetd is searched again, and how long a watch waits for one
// before it says so again.
var (
	FollowEvery  = 2 * time.Second
	researchNone = 15 * time.Second
	noneWait     = 20 * time.Second
)

// Follower keeps the TUI on the fleet of the tailnet this machine is on:
// when the tailnet changes, it moves to that tailnet's fleetd, and every
// watch in flight starts over there. With AskFirst it does not move by itself:
// it says in Held where the machine went, sends nothing, and moves at Follow.
type Follower struct {
	TS       tailnet.Statuser
	AskFirst bool
	say      io.Writer // where discovery speaks; nil in the TUI

	mu      sync.Mutex
	c       *Conn
	host    string        // fleetd's peer
	path    string        // how traffic flows to fleetd
	none    error         // the tailnet has no fleetd
	looked  time.Time     // when discovery last ran for none
	gen     chan struct{} // closed when the fleet changes
	watched chan struct{} // the gen the last watch answered from
	told    chan struct{} // the gen whose none a watch has said
	notice  string        // a switch, until the TUI takes it
	paused  bool          // Tailscale is being switched: c has no base, and nothing is sent
	held    string        // the tailnet this machine is on while c, of another, is kept
	let     string        // the tailnet that may be moved to
	turned  chan struct{} // closed when held changes
	asked   bool          // the move under way is a person's
	alone   bool          // the last move was nobody's wish
}

func NewFollower(ts tailnet.Statuser, c *Conn, host string) *Follower {
	f := &Follower{TS: ts, c: c, host: host, gen: make(chan struct{}), turned: make(chan struct{})}
	f.watched = f.gen
	c.stop = f.refusal
	return f
}

// Run polls tailscaled until ctx ends.
func (f *Follower) Run(ctx context.Context) {
	t := time.NewTicker(FollowEvery)
	defer t.Stop()
	for {
		f.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll reads the tailnet once, and moves to its fleet when it changed.
func (f *Follower) Poll(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, FollowEvery)
	st, err := UpStatus(pctx, f.TS, true)
	cancel()
	if err != nil {
		return // Tailscale down or switching: requests fail, and say so
	}
	f.mu.Lock()
	cur, none, looked, paused := f.c, f.none, f.looked, f.paused
	f.mu.Unlock()
	same := st.Tailnet == cur.Tailnet
	if !f.mayMove(cur, st.Tailnet) {
		return
	}
	if same && paused {
		return // not moved yet
	}
	if same && (cur.Base != "" || none != nil && time.Since(looked) < researchNone) {
		f.mu.Lock()
		f.path = PathTo(st, cur.Base, f.host)
		f.mu.Unlock()
		return
	}
	nf, err := FleetFor(st, f.say, false)
	if err == nil {
		if why := Lost(st, nf); why != "" {
			NoteToken(why) // before the lock: the TUI's own note takes it
		}
	}
	next := *cur
	next.Tailnet, next.Looked = st.Tailnet, false
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c != cur {
		return // a switch began meanwhile: st may be old
	}
	f.looked, f.paused = time.Now(), false
	f.held, f.let = "", ""
	f.alone, f.asked = !f.asked && !same, false
	if err != nil {
		next.Base, next.id = "", "" // the old fleet's is not this tailnet's
		if f.none == nil || f.c.Tailnet != st.Tailnet {
			f.notice = fmt.Sprintf("now on tailnet %s, which has no fleetd for this device", st.Tailnet)
			f.c, f.none = &next, err
			f.changed()
		}
		return
	}
	next.use(nf)
	f.c, f.none, f.host, f.path = &next, nil, nf.Host, PathTo(st, nf.URL, nf.Host)
	if !same || none != nil {
		f.notice = fmt.Sprintf("now on tailnet %s: fleetd %s", st.Tailnet, nf.Host)
	}
	SaveLast(st.Tailnet)
	f.changed()
}

// Pause stops all that is sent to the followed fleet, until poll lands on another or resume.
func (f *Follower) Pause() {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := *f.c
	next.Base = ""
	f.c, f.none, f.path, f.paused = &next, nil, "", true
	f.held, f.let, f.asked, f.alone = "", "", true, false
	f.changed()
}

// mayMove: with AskFirst, a host that is on the screen is left only for the
// tailnet that Follow named. Until then it is held, and goes on when this
// machine is back on its tailnet.
func (f *Follower) mayMove(cur *Conn, on string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.AskFirst || f.paused || cur.Base == "" || f.c != cur {
		return true
	}
	if on == cur.Tailnet {
		f.let, f.asked = "", false
		f.hold("")
		return true
	}
	if f.let == on {
		return true
	}
	f.hold(on)
	return false
}

// hold sets held; the caller holds mu.
func (f *Follower) hold(on string) {
	if f.held == on {
		return
	}
	f.held = on
	close(f.turned)
	f.turned = make(chan struct{})
}

// Held is the tailnet this machine went to while the host of another is
// kept, "" when none is; turned closes at its next change.
func (f *Follower) Held() (on string, turned <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held, f.turned
}

// Follow leaves the held host for the fleet of tailnet on. asked: a person
// chose it.
func (f *Follower) Follow(ctx context.Context, on string, asked bool) {
	f.mu.Lock()
	if f.held != on || on == "" {
		f.mu.Unlock()
		return // it went on, or back, meanwhile
	}
	f.let, f.asked = on, asked
	f.mu.Unlock()
	f.Poll(ctx)
}

// Leave is Pause before a person's switch to tailnet on. A held host is sent
// nothing already: it stays until this machine is on that tailnet, or back.
func (f *Follower) Leave(on string) {
	f.mu.Lock()
	held := f.held != ""
	if held {
		f.let, f.asked = on, true
	}
	f.mu.Unlock()
	if !held {
		f.Pause()
	}
}

// Alone: the last move was the tailnet's, and no person's wish.
func (f *Follower) Alone() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alone
}

// refusal is why nothing is sent while a host is held: its address may be
// another machine's on this tailnet.
func (f *Follower) refusal() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == "" {
		return nil
	}
	return fmt.Errorf("fleetd %s is gone: this machine is on tailnet %s now", f.host, f.held)
}

// Resume ends a pause: the fleet of the tailnet Tailscale is on now is followed again.
func (f *Follower) Resume(ctx context.Context) {
	f.mu.Lock()
	f.paused = false
	if f.held != "" {
		f.let, f.asked = "", false // the switch failed: the host stays held
	}
	f.mu.Unlock()
	f.Poll(ctx)
}

// waiting: c has no base because Tailscale is being switched, not for want of a fleetd.
func (f *Follower) waiting(c *Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c == c && c.Base == "" && f.none == nil
}

// Tell puts s in the TUI, as a switch's notice is.
func (f *Follower) Tell(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notice = s
}

// changed ends the current gen; the caller holds mu.
func (f *Follower) changed() {
	close(f.gen)
	f.gen = make(chan struct{})
}

// TakeNotice is the last switch's notice, once.
func (f *Follower) TakeNotice() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.notice
	f.notice = ""
	return n
}

func (f *Follower) Client() *Conn {
	c, _ := f.Current()
	return c
}

// Current is the client and the gen it belongs to.
func (f *Follower) Current() (*Conn, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c, f.gen
}

// Header is the fleet in the TUI's header: its tailnet, host and path.
func (f *Follower) Header() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.c.Tailnet
	if f.none != nil {
		return s + " · no fleetd"
	}
	s += " · " + f.host
	if f.held != "" {
		return s + " · gone: now on " + f.held
	}
	if f.path != "" {
		s += " · " + f.path
	}
	return s
}

// watch is a.Watch on the followed fleet: a watch in flight when the fleet
// changes starts over on the new one from nothing, so every view reloads.
func (f *Follower) watch(ctx context.Context, since uint64, w func(context.Context, uint64) (*fleetapi.Snapshot, error)) (*fleetapi.Snapshot, error) {
	for {
		f.mu.Lock()
		gen, none, waiting := f.gen, f.none, f.none == nil && f.c.Base == ""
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
