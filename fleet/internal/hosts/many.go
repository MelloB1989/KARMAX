package hosts

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// HostDesk is a host and its sessions. A host that is off keeps its last
// list; At is when that came.
type HostDesk struct {
	Status
	Desk *fleetapi.DeskList
	At   time.Time
}

// Many keeps the desks of all saved hosts, each asked in a goroutine of its
// own over connections of its own, so one that is off or slow holds up no
// other. It ends with the context given to Watch.
type Many struct {
	b   *Book
	ctx context.Context
	wg  sync.WaitGroup

	mu      sync.Mutex
	order   []*watched
	changed chan struct{}
}

type watched struct {
	rec  record
	end  context.CancelFunc // stops its goroutine
	kick chan struct{}      // look again now

	// Under Many.mu.
	desk  HostDesk
	round context.CancelFunc // ends what is being asked now
}

// How often the book and the tailnet are looked at, how a host is asked, and
// how much it may answer.
var (
	lookEvery  = 2 * time.Second
	pollWait   = 20 * time.Second // the host answers by then, changed or not
	pollGrace  = 5 * time.Second
	pollGap    = 250 * time.Millisecond // the least between two answers
	pauseFirst = time.Second            // after an error; doubled each time
	pauseMost  = 30 * time.Second
)

const (
	maxList     = 4 << 20
	maxSessions = 2000
	maxParts    = 40000  // objects and lists in one answer
	maxValues   = 400000 // commas
)

// Watch asks every saved host at once, and goes on until ctx ends. Hosts
// that are added, changed or removed later are noticed.
func (b *Book) Watch(ctx context.Context) *Many {
	m := &Many{b: b, ctx: ctx, changed: make(chan struct{})}
	m.sync()
	m.wg.Go(m.look)
	return m
}

// Hosts is every host as last seen, in the book's order. It never waits.
func (m *Many) Hosts() []HostDesk {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]HostDesk, len(m.order))
	for i, w := range m.order {
		out[i] = w.desk
		out[i].Has = maps.Clone(w.desk.Has)
	}
	return out
}

// Changed is closed at the next change of what Hosts gives.
func (m *Many) Changed() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changed
}

// tell wakes who waits for a change; the caller holds mu.
func (m *Many) tell() {
	close(m.changed)
	m.changed = make(chan struct{})
}

// look follows the book and the tailnet.
func (m *Many) look() {
	t := time.NewTicker(lookEvery)
	defer t.Stop()
	on := ""
	for {
		if st, err := m.b.tailscale(false); err == nil && st.Tailnet != on {
			if on != "" {
				m.moved()
			}
			on = st.Tailnet
		}
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
		}
		m.sync()
	}
}

// moved: this machine is on another tailnet. What was asked on the one
// before ends, and every tailnet host is looked at anew.
func (m *Many) moved() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.order {
		if w.rec.Reach != ReachTailnet {
			continue
		}
		if w.round != nil {
			w.round()
		}
		select {
		case w.kick <- struct{}{}:
		default:
		}
	}
}

// sync starts and stops goroutines so that there is one for each saved host.
func (m *Many) sync() {
	f, err := m.b.read()
	if err != nil || m.ctx.Err() != nil {
		return // a damaged book: what is followed stays
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	was := map[string]*watched{}
	for _, w := range m.order {
		was[w.rec.ID] = w
	}
	changed := len(f.Hosts) != len(m.order)
	order := make([]*watched, 0, len(f.Hosts))
	for i, h := range f.Hosts {
		w := was[h.ID]
		if w != nil && (w.rec.URL != h.URL || w.rec.SSH != h.SSH) {
			w.end()
			w = nil
		}
		if w == nil {
			ctx, end := context.WithCancel(m.ctx)
			w = &watched{rec: h, end: end, kick: make(chan struct{}, 1), desk: HostDesk{Status: Status{Host: h.Host, State: StateChecking}}}
			if old := was[h.ID]; old != nil {
				w.desk.Desk, w.desk.At = old.desk.Desk, old.desk.At
			}
			changed = true
			m.wg.Go(func() { defer end(); m.follow(ctx, w) })
		}
		delete(was, h.ID)
		if w.desk.Name != h.Name || w.desk.Profile != h.Profile {
			w.desk.Name, w.desk.Profile, changed = h.Name, h.Profile, true
		}
		changed = changed || i >= len(m.order) || m.order[i] != w
		order = append(order, w)
	}
	for _, w := range was {
		w.end()
		changed = true
	}
	m.order = order
	if changed {
		m.tell()
	}
}

// follow asks one host until ctx ends.
func (m *Many) follow(ctx context.Context, w *watched) {
	t := way(&w.rec)
	defer t.CloseIdleConnections()
	pause := pauseFirst
	for ctx.Err() == nil {
		round, end := context.WithCancel(ctx)
		m.mu.Lock()
		w.round = end
		m.mu.Unlock()
		answered, err := m.ask(round, w, t)
		cut := round.Err() != nil
		end()
		if ctx.Err() != nil {
			return
		}
		if !cut && err != nil {
			state, why := stateOf(err)
			m.set(w, func(d *HostDesk) { d.State, d.Why, d.Way = state, why, "" })
		}
		if answered {
			pause = pauseFirst
		}
		wait := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			wait.Stop()
			return
		case <-w.kick:
			wait.Stop()
			pause = pauseFirst
			continue
		case <-wait.C:
		}
		pause = min(2*pause, pauseMost)
	}
}

// ask checks a host and then keeps its list, until something fails.
// answered is whether it gave a list.
func (m *Many) ask(ctx context.Context, w *watched, t http.RoundTripper) (answered bool, err error) {
	c, err := m.b.conn(&w.rec, t)
	if err != nil {
		return false, &heldBack{StateDenied, err.Error()}
	}
	st := c.probe(ctx)
	if st.State != StateUp {
		return false, &heldBack{st.State, st.Why}
	}
	_ = m.b.lanContact(ctx, c, false) // the local way is a shortcut: Tailscale works without it
	m.seen(w, func(d *HostDesk) {
		d.State, d.Why, d.Scope, d.Has, d.Way = StateUp, m.b.lost(&w.rec), st.Scope, st.Has, c.Way()
	})
	since, gap := "", pollGap
	for {
		began := time.Now()
		l, err := c.list(ctx, since)
		if err != nil {
			var se *StatusError
			if errors.As(err, &se) && se.Code == http.StatusNotFound {
				err = &heldBack{StateUp, se.Msg} // there, with its desk switched off
			}
			return answered, err
		}
		answered = true
		same := l.Version != "" && l.Version == since
		m.seen(w, func(d *HostDesk) {
			if !same {
				d.Desk = l
			}
			d.At, d.Way = time.Now(), c.Way()
		})
		since = l.Version
		// A host that does not wait before it says that nothing changed is asked ever less.
		if same && time.Since(began) < pollWait/4 {
			gap = min(2*gap, 20*pollGap)
		} else {
			gap = pollGap
		}
		select {
		case <-ctx.Done():
			return answered, ctx.Err()
		case <-time.After(max(0, gap-time.Since(began))):
		}
	}
}

// list is the host's sessions, once they are no longer version since.
func (c *Conn) list(ctx context.Context, since string) (*fleetapi.DeskList, error) {
	wait := time.Duration(0)
	q := url.Values{}
	if since != "" {
		wait = pollWait
		q.Set("since", since)
		q.Set("wait", strconv.Itoa(max(1, int(pollWait/time.Second))))
	}
	ctx, cancel := context.WithTimeout(ctx, wait+pollGrace)
	defer cancel()
	var l fleetapi.DeskList
	if err := c.get(ctx, fleetapi.PathDesk+"?"+q.Encode(), maxList, sound, &l); err != nil {
		return nil, err
	}
	if len(l.Sessions) > maxSessions {
		return nil, fmt.Errorf("it lists more than %d sessions", maxSessions)
	}
	cleanList(&l)
	return &l, nil
}

// sound refuses an answer of very many small parts, which would take far
// more memory once decoded than it did on the way.
func sound(b []byte) error {
	parts, values, quoted := 0, 0, false
	for i := 0; i < len(b); i++ {
		switch ch := b[i]; {
		case quoted && ch == '\\':
			i++
		case ch == '"':
			quoted = !quoted
		case quoted:
		case ch == '{' || ch == '[':
			parts++
		case ch == ',':
			values++
		}
	}
	if parts > maxParts || values > maxValues {
		return errors.New("its list has too many parts")
	}
	return nil
}

// set changes what is shown of w, and tells of it when it is another thing now.
func (m *Many) set(w *watched, do func(d *HostDesk)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	was := w.desk
	do(&w.desk)
	w.desk.Why, w.desk.Scope = Plain(w.desk.Why), Plain(w.desk.Scope)
	if d := w.desk; d.State != was.State || d.Why != was.Why || d.Scope != was.Scope || d.Desk != was.Desk || !maps.Equal(d.Has, was.Has) {
		m.tell()
	}
}

// seen is set for an answer: the host was there now.
func (m *Many) seen(w *watched, do func(d *HostDesk)) {
	now := time.Now()
	m.set(w, func(d *HostDesk) { do(d); d.Seen = now })
	m.b.touch(w.rec.ID, now)
}
