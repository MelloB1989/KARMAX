package hosts

import (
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

// itself is nil when a tailnet address is h's device now. Tailscale vouches
// for the device behind an address, so a name or an address that went to
// another device is noticed before anything is sent.
func (b *Book) itself(h *record, token bool) error {
	st, err := b.tailscale(token)
	if err != nil {
		return &heldBack{StateOff, fmt.Sprintf("Tailscale does not say which tailnet this is (%v)", err)}
	}
	if st.Tailnet != h.Tailnet {
		return &heldBack{StateNeedsSwitch, fmt.Sprintf("Tailscale is on tailnet %s now, not %s", st.Tailnet, h.Tailnet)}
	}
	p, ok := peerAt(st, h.URL)
	switch {
	case !ok && h.Device == "": // a name Tailscale does not know, as before
		return nil
	case !ok:
		return &heldBack{StateOff, "its device is not on the tailnet any more"}
	case p.ID == "" || p.ID == h.Device:
		return nil
	case h.Device == "":
		return b.pin(h, p.ID)
	}
	tok, err := b.token(h)
	if err != nil {
		return err
	}
	if tok != "" || !st.Trusted(p) {
		return &heldBack{StateDenied, fmt.Sprintf("another device is at its address now; if you know it is yours, run %s hosts add %s", Program, h.URL)}
	}
	if err := b.pin(h, p.ID); err != nil {
		return err
	}
	NoteToken(fmt.Sprintf("%s is a new device in Tailscale, and yours as before: it is used from now on", h.Name))
	return nil
}

// pin keeps the device that h is.
func (b *Book) pin(h *record, device string) error {
	h.Device = device
	return b.edit(func(f *bookFile) error {
		if r := f.byID(h.ID); r != nil && r.URL == h.URL {
			r.Device = device
		}
		return nil
	})
}

// guard is asked before each request to h: h must still be saved as it was
// when the client was made, and be itself.
func (b *Book) guard(h record) func(ctx context.Context, token bool) error {
	return func(_ context.Context, token bool) error {
		f, err := b.read()
		if err != nil {
			return err
		}
		now := f.byID(h.ID)
		if now == nil || now.Reach != h.Reach || now.URL != h.URL || now.SSH != h.SSH || now.Tailnet != h.Tailnet {
			return &heldBack{StateOff, "this host is not saved any more as it was"}
		}
		if now.Reach != ReachTailnet {
			return nil
		}
		return b.itself(now, token)
	}
}

// savedGuard is guard for a Conn that was not made by a Book.
func savedGuard(c *Conn) func(ctx context.Context, token bool) error {
	return func(ctx context.Context, token bool) error {
		if !token {
			return nil
		}
		if b, err := Open(""); err == nil {
			if f, err := b.read(); err == nil {
				if h := f.at(c.Tailnet, c.Base); h != nil {
					return b.itself(h, token)
				}
			}
		}
		return onTailnet(ctx, c.Tailnet)
	}
}

// way is a new set of connections to h.
func way(h *record) *http.Transport {
	t := &http.Transport{Proxy: proxyFor, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
	switch h.Reach {
	case ReachSSH:
		t = sshdial.Client(h.SSH, hostPort(h.URL)).Transport.(*http.Transport)
	case ReachLocal:
		t.Proxy = nil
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
	b.mu.Unlock()
	if t != nil {
		t.CloseIdleConnections()
	}
}

// touch keeps the time a host answered, at most once a minute.
func (b *Book) touch(id string, at time.Time) {
	if h, err := b.saved(id); err != nil || at.Sub(h.Seen) < time.Minute {
		return
	}
	_ = b.edit(func(f *bookFile) error {
		if h := f.byID(id); h != nil {
			h.Seen = at
		}
		return nil
	})
}

const (
	checkWait = 10 * time.Second // for each question of a check
	maxSmall  = 1 << 20          // whoami, the routes, healthz
)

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
	if errors.Is(err, context.DeadlineExceeded) {
		return StateOff, "it did not answer in time"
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
		st.Seen = time.Now()
		b.touch(id, st.Seen)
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
	switch r.Reach {
	case ReachTailnet:
		ts, err := b.tailscale(true)
		if err != nil {
			return fail(fmt.Errorf("Tailscale does not say which tailnet this is: %w", err))
		}
		if r.Tailnet != "" && r.Tailnet != ts.Tailnet {
			return fail(&heldBack{StateNeedsSwitch, fmt.Sprintf("Tailscale is on tailnet %s now, not %s", ts.Tailnet, r.Tailnet)})
		}
		fl = FleetAt(ts, r.URL)
		r.Tailnet, r.Machine, r.Device = ts.Tailnet, fl.Host, fl.Device
		c.here = func(context.Context, bool) error { // the same device to the end
			now, err := b.tailscale(true)
			if err != nil {
				return err
			}
			if p, _ := peerAt(now, r.URL); now.Tailnet != r.Tailnet || p.ID != r.Device {
				return &heldBack{StateOff, "Tailscale moved while it was asked"}
			}
			return nil
		}
	default:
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
			had := f.Defaults[r.Tailnet]
			if o, err = b.put(f, fl); err != nil {
				return err
			}
			if had != "" && f.byID(had) != nil { // it is added, not chosen
				f.Defaults[r.Tailnet] = had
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
		if h.Name != "" {
			o.Name = h.Name
			if o.Reach == ReachTailnet {
				o.Label = h.Name
			}
		}
		st.Host = o.Host
		return nil
	})
	return st, err
}

// newRecord is what a person gave, made whole.
func newRecord(h Host) (*record, error) {
	r := &record{Host: Host{ID: newID(), Name: h.Name, Reach: h.Reach, SSH: strings.TrimSpace(h.SSH), Tailnet: h.Tailnet, Profile: h.Profile}}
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
