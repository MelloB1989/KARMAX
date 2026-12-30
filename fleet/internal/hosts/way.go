package hosts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/sshdial"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// State is what a host is found to be.
type State string

const (
	StateUp          State = "up"
	StateOff         State = "off"
	StateDenied      State = "denied"
	StateNeedsSwitch State = "needs-switch" // it is on another tailnet than this machine
	StateChecking    State = "checking"
)

// Status is a host and what it was found to be. Why is for a person; Has are
// the routes that the host lists, as "GET /v1/desk".
type Status struct {
	Host
	State State
	Why   string
	Scope string
	Has   map[string]bool
	// Way is how it answered: WayLAN or WayTailnet; "" for a host off the tailnets, or not up.
	Way string
}

// heldBack is a request that was not sent, and what that makes of its host.
type heldBack struct {
	state State
	why   string
}

func (e *heldBack) Error() string { return e.why + ": nothing was sent" }

// tailscaleSeen is what Tailscale said last, for calls that come together.
type tailscaleSeen struct {
	mu  sync.Mutex
	at  time.Time
	st  *tailnet.Status
	err error
}

var seenFor = time.Second // tests shorten it

// tailscale is what Tailscale says now, or, unless fresh, said a moment ago.
func (b *Book) tailscale(fresh bool) (*tailnet.Status, error) {
	b.seen.mu.Lock()
	defer b.seen.mu.Unlock()
	if !fresh && time.Since(b.seen.at) < seenFor {
		return b.seen.st, b.seen.err
	}
	// Not the caller's context: its end would be the answer for the others.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var st *tailnet.Status
	ts, err := Tailscaled()
	if err == nil {
		st, err = UpStatus(ctx, ts, true)
	}
	b.seen.at, b.seen.st, b.seen.err = time.Now(), st, err
	return st, err
}

// onTailnet is what Tailscale says now, when this machine is on tailnet.
func (b *Book) onTailnet(tailnet string, token bool) (*tailnet.Status, error) {
	st, err := b.tailscale(token)
	if err != nil {
		return nil, &heldBack{StateOff, fmt.Sprintf("Tailscale does not say which tailnet this is (%v)", err)}
	}
	if st.Tailnet != tailnet {
		return nil, &heldBack{StateNeedsSwitch, fmt.Sprintf("Tailscale is on tailnet %s now, not %s", st.Tailnet, tailnet)}
	}
	return st, nil
}

// loopback is the address of a base on this machine itself.
func loopback(base string) (netip.Addr, bool) {
	u, err := url.Parse(base)
	if err != nil {
		return netip.Addr{}, false
	}
	if strings.EqualFold(u.Hostname(), "localhost") {
		return netip.AddrFrom4([4]byte{127, 0, 0, 1}), true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return ip.Unmap(), err == nil && ip.Unmap().IsLoopback()
}

// addressOf is where p is: the address that base has, else p's own.
func addressOf(p tailnet.Peer, base string) netip.Addr {
	if u, err := url.Parse(base); err == nil {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
			return ip.Unmap()
		}
	}
	ip, _ := p.IPv4()
	return ip
}

// placeOf is where p is, by h's address. Through a proxy, whose program
// answers at an address of this machine could not be told.
func placeOf(st *tailnet.Status, p tailnet.Peer, h *record) (place, error) {
	at := place{Addr: addressOf(p, h.URL), also: h.Account, fix: accountFix(h.URL)}
	at.own = at.IsValid() && st.Self.Has(at.String())
	if at.own && !LocalIP(at.Addr) {
		_, port, _ := net.SplitHostPort(hostPort(h.URL))
		return place{}, &heldBack{StateDenied, fmt.Sprintf("%s is this machine's own address in Tailscale, but none of its interfaces has it, so whose program answers there cannot be told; save the host by its loopback address: %s hosts add http://127.0.0.1:%s", at, Program, port)}
	}
	return at, nil
}

// itself is the address of h's device, when that is what h's address names
// now. Tailscale vouches for the device and for its address, so nothing
// depends on what a resolver says. token: the request carries a credential.
func (b *Book) itself(h *record, token bool) (place, error) {
	none := place{}
	st, err := b.onTailnet(h.Tailnet, token)
	if err != nil {
		return none, err
	}
	if _, ok := loopback(h.URL); ok {
		return ownLoopback(h)
	}
	p, ok := peerAt(st, h.URL)
	switch {
	case !ok && h.Device != "":
		return none, &heldBack{StateOff, Lost(st, h.fleet())}
	case !ok && token:
		return none, &heldBack{StateDenied, Lost(st, h.fleet())}
	case !ok:
		return none, nil
	}
	at, err := placeOf(st, p, h)
	if err != nil {
		return none, err
	}
	switch {
	case p.ID == "" && token:
		return none, &heldBack{StateDenied, "Tailscale does not say which device is at its address"}
	case p.ID == "", p.ID == h.Device && !(token && h.Unconfirmed):
		return at, nil
	case h.Device == "":
		return at, b.pin(h, p.ID, false)
	}
	// Another device, or one that was taken without the person's word.
	tok, err := b.token(h)
	if err != nil {
		return none, err
	}
	if token || tok != "" || envTokenFor(h.Tailnet) || !st.Trusted(p) {
		return none, &heldBack{StateDenied, fmt.Sprintf("another device is at its address now; if you know it is yours, run %s hosts add %s", Program, h.URL)}
	}
	if err := b.pin(h, p.ID, true); err != nil {
		return none, err
	}
	NoteToken(fmt.Sprintf("%s is a new device in Tailscale, and yours as before: it is used from now on", h.Name))
	return at, nil
}

// pin keeps the device that h is. unconfirmed: it took the place of another
// one, and no person has said yet that it is theirs.
func (b *Book) pin(h *record, device string, unconfirmed bool) error {
	h.Device, h.Unconfirmed = device, unconfirmed
	return b.edit(func(f *bookFile) error {
		if r := f.byID(h.ID); r != nil && r.URL == h.URL {
			r.Device, r.Unconfirmed = device, unconfirmed
		}
		return nil
	})
}

// guard is asked before each request to h: h must still be saved as it was
// when the client was made, and be itself.
func (b *Book) guard(h record) func(ctx context.Context, token bool) (place, error) {
	return func(_ context.Context, token bool) (place, error) {
		f, err := b.read()
		if err != nil {
			return place{}, err
		}
		now := f.byID(h.ID)
		if now == nil || now.Reach != h.Reach || now.URL != h.URL || now.SSH != h.SSH || now.Tailnet != h.Tailnet {
			return place{}, &heldBack{StateOff, "this host is not saved any more as it was"}
		}
		if now.Reach != ReachTailnet {
			return ownLoopback(now)
		}
		return b.itself(now, token)
	}
}

// ownLoopback is the address of a host on this machine, where proveOwner
// looks at each connection; or of one that ssh reaches at its own: ssh has
// checked that machine's key, and nobody which account holds the port there.
func ownLoopback(h *record) (place, error) {
	ip, ok := loopback(h.URL)
	if !ok {
		return place{}, &heldBack{StateOff, "its address is not a loopback one"}
	}
	return place{Addr: ip, own: true, also: h.Account, fix: accountFix(h.URL)}, nil
}

// savedGuard is guard for a Conn that was not made by a Book. A request
// without a credential goes where it always went.
func savedGuard(c *Conn) func(ctx context.Context, token bool) (place, error) {
	return func(_ context.Context, token bool) (place, error) {
		none := place{}
		if !token {
			return none, nil
		}
		b, err := Open("")
		if err != nil {
			return none, err
		}
		f, err := b.read()
		if err != nil {
			return none, err
		}
		if h := f.at(c.Tailnet, c.Base); h != nil {
			return b.itself(h, token)
		}
		if _, err := b.onTailnet(c.Tailnet, token); err != nil {
			return none, err
		}
		if _, ok := loopback(c.Base); ok {
			return ownLoopback(&record{Host: Host{URL: c.Base}})
		}
		return none, &heldBack{StateOff, "this host is not saved"}
	}
}

// way is a new set of connections to h.
func way(h *record) *http.Transport {
	t := &http.Transport{Proxy: proxyFor, DialContext: dialTo(&net.Dialer{Timeout: 10 * time.Second})}
	if h.Reach == ReachSSH {
		t = sshdial.Client(h.SSH, hostPort(h.URL)).Transport.(*http.Transport)
	}
	t.MaxIdleConnsPerHost = 4 // through ssh, a connection is a process: keep a few
	t.IdleConnTimeout, t.TLSHandshakeTimeout, t.MaxResponseHeaderBytes = 30*time.Second, 10*time.Second, 64<<10
	return t
}

func hostPort(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// conn is one way to h, over t.
func (b *Book) conn(h *record, t http.RoundTripper) (*Conn, error) {
	c := &Conn{Base: h.URL, Host: h.Name, Tailnet: h.Tailnet, Reached: h.Seen, Looked: true,
		id: h.ID, way: t, book: b, remote: h.Reach == ReachSSH, here: b.guard(*h)}
	if h.Reach == ReachTailnet {
		c.lan = b.lanFor(h)
		return c, nil // Tailscale says who this is; the operator's token is for decisions, see AsOperator
	}
	tok, err := b.token(h)
	if err != nil {
		return nil, err
	}
	if tok == "" {
		return nil, fmt.Errorf("no token is kept for %s: run %s hosts add again", h.Name, Program)
	}
	c.Token = tok
	return c, nil
}

func (b *Book) saved(id string) (*record, error) {
	f, err := b.read()
	if err != nil {
		return nil, err
	}
	h := f.byID(id)
	if h == nil {
		return nil, errNoHost
	}
	return h, nil
}

// Conn is a way to a host for commands that need more than Client.
func (b *Book) Conn(id string) (*Conn, error) {
	h, err := b.saved(id)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	t := b.ways[id]
	if t == nil {
		t = way(h)
		b.ways[id] = t
	}
	b.mu.Unlock()
	return b.conn(h, t)
}

// Client is bound to one host: its address, its token, nothing else.
func (b *Book) Client(id string) (fleetapi.Client, error) {
	c, err := b.Conn(id)
	if err != nil {
		return nil, err
	}
	return &API{C: c, From: b.as()}, nil
}

// HTTP is a client for one host that attaches its token itself, and its base address.
func (b *Book) HTTP(id string) (*http.Client, string, error) {
	c, err := b.Conn(id)
	if err != nil {
		return nil, "", err
	}
	return c.HTTP(), c.Base, nil
}

// As names the session that a Client made from now on writes as.
func (b *Book) As(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.from = name
}

func (b *Book) as() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.from
}

func (b *Book) closeWay(id string) {
	b.mu.Lock()
	t := b.ways[id]
	delete(b.ways, id)
	p := b.lans[id]
	delete(b.lans, id)
	delete(b.lanAsked, id)
	b.mu.Unlock()
	if p != nil {
		p.drop("")
	}
	if t != nil {
		t.CloseIdleConnections()
	}
}

// justNow: seen is less than a minute before now. A time after now, from a
// clock that was wrong, is not.
func justNow(seen, now time.Time) bool {
	d := now.Sub(seen)
	return d >= 0 && d < time.Minute
}

// touch keeps the time a host answered, at most once a minute.
func (b *Book) touch(id string, at time.Time) {
	if h, err := b.saved(id); err != nil || justNow(h.Seen, at) {
		return
	}
	_ = b.edit(func(f *bookFile) error {
		if h := f.byID(id); h != nil {
			h.Seen = at
		}
		return nil
	})
}

var checkWait = 10 * time.Second // for each question of a check

const maxSmall = 1 << 20 // of whoami, the routes and healthz

// get asks for a JSON answer of at most limit bytes.
func (c *Conn) get(ctx context.Context, path string, limit int64, sound func([]byte) error, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		return &StatusError{Code: resp.StatusCode, Msg: said(e.Error), Body: b}
	}
	if int64(len(b)) > limit {
		return fmt.Errorf("it answered with more than %d MB", limit>>20)
	}
	if sound != nil {
		if err := sound(b); err != nil {
			return err
		}
	}
	if json.Unmarshal(b, out) != nil {
		return errors.New("it answered, but not as a desk does")
	}
	return nil
}

// said is a host's own words, safe and short enough to show.
func said(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

// probe asks the host behind c who this machine is to it, and what it has.
func (c *Conn) probe(ctx context.Context) (st Status) {
	var who struct{ Scope string }
	wctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	if err := c.get(wctx, "/v1/whoami", maxSmall, nil, &who); err != nil {
		st.State, st.Why = stateOf(err)
		return st
	}
	if who.Scope == "" {
		return Status{State: StateOff, Why: "it answered, but not as a desk does"}
	}
	st.State, st.Scope = StateUp, said(who.Scope)
	var idx struct {
		Routes []struct{ Route string }
	}
	rctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	if c.get(rctx, "/v1", maxSmall, nil, &idx) == nil {
		st.Has = make(map[string]bool, len(idx.Routes))
		for _, r := range idx.Routes {
			st.Has[r.Route] = true
		}
	}
	return st
}

// stateOf is what a failed request makes of its host.
func stateOf(err error) (State, string) {
	var held *heldBack
	if errors.As(err, &held) {
		return held.state, held.why
	}
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
		return StateDenied, se.Msg
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if why := notThere(err); why != "" {
		return StateOff, why
	}
	return StateOff, said(err.Error())
}

// Check asks a host now.
func (b *Book) Check(ctx context.Context, id string) Status {
	h, err := b.saved(id)
	if err != nil {
		return Status{Host: Host{ID: id}, State: StateOff, Why: err.Error()}
	}
	c, err := b.Conn(id)
	if err != nil {
		return Status{Host: h.Host, State: StateDenied, Why: err.Error()}
	}
	st := c.probe(ctx)
	st.Host = h.Host
	if st.State == StateUp {
		st.Seen, st.Why = time.Now(), b.lost(h)
		b.touch(id, st.Seen)
		_ = b.lanContact(ctx, c, false) // the local way is a shortcut: Tailscale works without it
		st.Way = c.Way()
	}
	return st
}

// The files that hold the owner's token on a host, under its home.
const (
	fleetdToken = ".karmax/fleet/operator.token"
	deskToken   = ".config/fleetdesk/host/owner.token"
)

// Add checks h, and saves it when it answers. A host at an address that is
// saved already is that host: its device or its token is taken anew.
func (b *Book) Add(ctx context.Context, h Host) (Status, error) {
	r, err := newRecord(h)
	if err != nil {
		return Status{Host: h}, err
	}
	fail := func(err error) (Status, error) {
		s, why := stateOf(err)
		if notThere(err) != "" {
			err = errors.New(why)
		}
		return Status{Host: r.Host, State: s, Why: why}, err
	}
	if f, err := b.read(); err != nil {
		return fail(err)
	} else if h.Name != "" {
		same := ""
		if o := f.same(r); o != nil {
			same = o.ID
		}
		if err := f.mayBe(h.Name, same); err != nil {
			return fail(err)
		}
	}
	t := way(r)
	defer t.CloseIdleConnections()
	c := &Conn{Base: r.URL, way: t, Looked: true, remote: r.Reach == ReachSSH}
	fl := Fleet{}
	keepAccount := func() { // the one that the person named before
		if f, err := b.read(); err == nil && r.Account == 0 {
			if o := f.same(r); o != nil {
				r.Account = o.Account
			}
		}
	}
	switch r.Reach {
	case ReachTailnet:
		ts, err := b.tailscale(true)
		if err != nil {
			return fail(fmt.Errorf("Tailscale does not say which tailnet this is: %w", err))
		}
		if r.Tailnet != "" && r.Tailnet != ts.Tailnet {
			return fail(&heldBack{StateNeedsSwitch, fmt.Sprintf("Tailscale is on tailnet %s now, not %s", ts.Tailnet, r.Tailnet)})
		}
		if err := Several(ts, r.URL); err != nil {
			return fail(err)
		}
		if p, ok := peerAt(ts, r.URL); ok && p.ID == ts.Self.ID {
			pu, _ := url.Parse(r.URL) // peerAt has read it
			return fail(fmt.Errorf("%s is this machine itself, which has no rights over its own tailnet address: %s hosts add 127.0.0.1:%s", said(pu.Hostname()), Program, cmp.Or(pu.Port(), "80")))
		}
		fl = FleetAt(ts, r.URL)
		fl.Named = true
		r.Tailnet, r.Machine, r.Device = ts.Tailnet, fl.Host, fl.Device
		p, _ := peerAt(ts, r.URL)
		if at := addressOf(p, r.URL); r.Account != 0 && !at.IsLoopback() && !ts.Self.Has(at.String()) {
			return fail(errNotHere)
		}
		c.here = func(context.Context, bool) (place, error) { // the same device to the end
			now, err := b.tailscale(true)
			if err != nil {
				return place{}, err
			}
			p, known := peerAt(now, r.URL)
			if now.Tailnet != r.Tailnet || p.ID != r.Device {
				return place{}, &heldBack{StateOff, "Tailscale moved while it was asked"}
			}
			if !known {
				return place{}, nil
			}
			return placeOf(now, p, r)
		}
		keepAccount()
	default:
		keepAccount()
		c.here = func(context.Context, bool) (place, error) { return ownLoopback(r) }
		if c.Token, err = ownersToken(ctx, r, c); err != nil {
			return fail(err)
		}
	}
	st := c.probe(ctx)
	st.Host = r.Host
	if st.State != StateUp {
		return st, errors.New(st.Why)
	}
	r.Seen = time.Now()
	instead := ""
	err = b.edit(func(f *bookFile) error {
		o := f.same(r)
		if h.Name != "" {
			id := ""
			if o != nil {
				id = o.ID
			}
			if err := f.mayBe(h.Name, id); err != nil {
				return err
			}
		}
		if r.Reach == ReachTailnet {
			had := ""
			if d := f.defaultOf(r.Tailnet); d != nil {
				had = d.ID
			}
			if o, err = b.put(f, fl); err != nil {
				return err
			}
			if d := f.byID(had); d != nil && d != o { // it is added, not chosen
				if b.lost(d) == "" || fl.Device == "" {
					f.Defaults[r.Tailnet] = had
				} else {
					instead = fmt.Sprintf("commands on tailnet %s use %s from now on, for Tailscale knows no device at %s; that host is still saved, as %s, and its token stays with it", r.Tailnet, r.URL, d.URL, d.Name)
				}
			}
		} else {
			if o == nil {
				r.Name = f.freeName(sshName(r), "")
				f.Hosts = append(f.Hosts, *r)
				o = &f.Hosts[len(f.Hosts)-1]
			}
			o.Seen = r.Seen
			if err := os.MkdirAll(b.folder(o), 0o700); err != nil {
				return err
			}
			if err := WriteWhole(filepath.Join(b.folder(o), TokenFile), []byte(c.Token+"\n"), 0o600); err != nil {
				return err
			}
		}
		o.Account = r.Account
		if h.Name != "" {
			o.Name = h.Name
			if o.Reach == ReachTailnet {
				o.Label = h.Name
			}
		}
		st.Host = o.Host
		if st.Why = b.lost(o); st.Why == "" {
			st.Why = instead
		}
		return nil
	})
	b.closeWay(st.ID) // it may have been proven for another account
	return st, err
}

// newRecord is what a person gave, made whole.
func newRecord(h Host) (*record, error) {
	r := &record{Host: Host{ID: newID(), Name: h.Name, Reach: h.Reach, SSH: strings.TrimSpace(h.SSH), Tailnet: h.Tailnet, Profile: h.Profile, Account: h.Account}}
	u := strings.TrimRight(strings.TrimSpace(h.URL), "/")
	if u == "" && (r.SSH != "" || r.Reach == ReachLocal) {
		u = "http://127.0.0.1:7878"
	}
	if u != "" && !strings.Contains(u, "://") {
		if _, _, err := net.SplitHostPort(u); err != nil {
			u = net.JoinHostPort(strings.Trim(u, "[]"), "7878")
		}
		u = "http://" + u
	}
	pu, err := url.Parse(u)
	if err != nil || pu.Scheme != "http" && pu.Scheme != "https" || pu.Hostname() == "" || pu.User != nil || pu.Path != "" || pu.RawQuery != "" || pu.Fragment != "" {
		return nil, fmt.Errorf("%q is not a host's address, as http://box-a.example.ts.net:7878", said(h.URL))
	}
	r.URL = pu.Scheme + "://" + strings.ToLower(pu.Host)
	ip, _ := netip.ParseAddr(pu.Hostname())
	loop := ip.IsLoopback() || strings.EqualFold(pu.Hostname(), "localhost")
	if r.Reach == "" {
		switch {
		case r.SSH != "":
			r.Reach = ReachSSH
		case loop:
			r.Reach = ReachLocal
		default:
			r.Reach = ReachTailnet
		}
	}
	switch {
	case r.Reach == ReachSSH && r.Account != 0:
		return nil, errNotHere
	case r.Reach == ReachSSH && (r.SSH == "" || !loop):
		return nil, errors.New("over ssh a host is [user@]host[:port], and its desk is at that machine's own 127.0.0.1")
	case r.Reach != ReachSSH && r.SSH != "", r.Reach == ReachLocal && !loop, r.Reach != ReachTailnet && r.Tailnet != "":
		return nil, errors.New("a host is reached in one way: by its tailnet address, or over ssh, or on this machine")
	case r.Reach != ReachTailnet && r.Reach != ReachSSH && r.Reach != ReachLocal:
		return nil, fmt.Errorf("there is no way to a host called %q", said(string(r.Reach)))
	}
	return r, nil
}

func sshName(r *record) string {
	if r.Reach == ReachLocal {
		return "this-machine"
	}
	_, n, ok := strings.Cut(r.SSH, "@")
	if !ok {
		n = r.SSH
	}
	if h, _, err := net.SplitHostPort(n); err == nil {
		n = h
	}
	return n
}

// same is the saved host that r is: by its device or its address.
func (f *bookFile) same(r *record) *record {
	if r.Reach == ReachTailnet {
		if h := f.withDevice(r.Tailnet, r.Device); h != nil {
			return h
		}
		return f.at(r.Tailnet, r.URL)
	}
	for i := range f.Hosts {
		if h := &f.Hosts[i]; h.Reach == r.Reach && h.SSH == r.SSH && h.URL == r.URL {
			return h
		}
	}
	return nil
}

// ownersToken reads the token of the service that answers at r. fleetd and
// fleetdesk host each have their own, and the one is never sent to the other:
// the service says which it is before any token is read.
func ownersToken(ctx context.Context, r *record, c *Conn) (string, error) {
	hctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	var is struct{ Kind string }
	if err := c.get(hctx, "/healthz", maxSmall, nil, &is); err != nil {
		return "", err
	}
	file := fleetdToken
	if is.Kind == "desk" {
		file = deskToken
	}
	var tok string
	if r.Reach == ReachSSH {
		b, err := sshdial.Cat(hctx, r.SSH, "~/"+file)
		if err != nil {
			return "", fmt.Errorf("the owner's token could not be read: %w", err)
		}
		tok = strings.TrimSpace(string(b))
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if tok, err = ReadOperatorToken(filepath.Join(home, file)); err != nil {
			return "", err
		}
	}
	if tok == "" || len(tok) > 4096 || strings.IndexFunc(tok, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return "", fmt.Errorf("there is no owner's token in ~/%s there", file)
	}
	return tok, nil
}

// Current is the host that a command without --host uses: the one chosen off
// the tailnets, else the default of the tailnet this machine is on, else of
// the one used last.
func (b *Book) Current() (Host, error) {
	f, err := b.read()
	if err != nil {
		return Host{}, err
	}
	if h := f.byID(f.Chosen); h != nil {
		return h.Host, nil
	}
	if st, err := b.tailscale(false); err == nil {
		if h := f.defaultOf(st.Tailnet); h != nil {
			return h.Host, nil
		}
		return Host{}, fmt.Errorf("no host is saved on tailnet %s", st.Tailnet)
	}
	if l, ok := LastFleet(); ok {
		if h := f.byID(l.ID); h != nil {
			return h.Host, nil
		}
	}
	return Host{}, errors.New("no host is chosen")
}

// Use makes a host the current one. One on another tailnet asks Tailscale to
// switch, and waits until the host says who this is.
func (b *Book) Use(ctx context.Context, id string) error {
	h, err := b.saved(id)
	if err != nil {
		return err
	}
	if h.Reach == ReachTailnet {
		st, err := b.tailscale(true)
		if err != nil {
			return fmt.Errorf("Tailscale does not say which tailnet this is: %w", err)
		}
		if st.Tailnet != h.Tailnet {
			if err := SwitchRefusal(LoadFleets()); err != nil {
				return err
			}
			ts, err := Tailscaled()
			if err != nil {
				return err
			}
			at := func(ctx context.Context) (string, string) {
				st, err := UpStatus(ctx, ts, false)
				if err != nil {
					return "", ""
				}
				if st.Tailnet == h.Tailnet {
					return st.Tailnet, h.URL
				}
				return st.Tailnet, ""
			}
			if _, err := SwitchFleet(ctx, ts, h.fleet(), at, nil); err != nil {
				return err
			}
		}
	}
	return b.edit(func(f *bookFile) error {
		if f.byID(id) == nil {
			return errNoHost
		}
		if h.Reach == ReachTailnet {
			f.Defaults[h.Tailnet], f.Chosen = id, ""
		} else {
			f.Chosen = id
		}
		return nil
	})
}
