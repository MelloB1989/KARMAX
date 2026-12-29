//go:build unix

package deskhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

const (
	hostIP   = "100.64.0.1"
	laptopIP = "100.64.0.2"
	ada      = "ada@example.com"
	grace    = "grace@example.com"
)

// fakeTailscale is a tailnet of the test's own.
type fakeTailscale struct {
	mu     sync.Mutex
	status tailnet.Status
	err    error
	who    map[string]tailnet.Who // by address
}

func (f *fakeTailscale) set(do func(*fakeTailscale)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do(f)
}

func (f *fakeTailscale) WhoIs(_ context.Context, addr string) (tailnet.Who, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ip, _, _ := net.SplitHostPort(addr)
	w, ok := f.who[ip]
	if !ok {
		return w, tailnet.ErrNotPeer
	}
	return w, nil
}

func (f *fakeTailscale) Status(_ context.Context, peers bool) (*tailnet.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	s := f.status
	if !peers {
		s.Peers = nil
	}
	return &s, nil
}

func laptop() tailnet.Who {
	return tailnet.Who{Login: ada, Name: "Ada", Node: "laptop.example.ts.net", StableID: "n-laptop"}
}

func adasTailnet() *fakeTailscale {
	return &fakeTailscale{
		status: tailnet.Status{Running: true, Self: tailnet.Peer{ID: "n-host", HostName: "box-a", DNSName: "box-a.example.ts.net", Login: ada, IPs: []netip.Addr{netip.MustParseAddr(hostIP)}}},
		who: map[string]tailnet.Who{
			hostIP:   {Login: ada, Name: "Ada", Node: "box-a.example.ts.net", StableID: "n-host"},
			laptopIP: laptop(),
		},
	}
}

// pipes is the tailnet's listener: who dials chooses the address it comes from.
type pipes struct {
	addr  net.Addr
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *pipes) Close() error   { p.once.Do(func() { close(p.done) }); return nil }
func (p *pipes) Addr() net.Addr { return p.addr }

type pipeConn struct {
	net.Conn
	local, remote net.Addr
}

func (c pipeConn) LocalAddr() net.Addr  { return c.local }
func (c pipeConn) RemoteAddr() net.Addr { return c.remote }

func (p *pipes) dial(from string) (net.Conn, error) {
	mine, its := net.Pipe()
	select {
	case p.conns <- pipeConn{its, p.addr, net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(from), 40000))}:
		return mine, nil
	case <-p.done:
		return nil, errors.New("closed")
	}
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

type rig struct {
	t        *testing.T
	dir      string
	loopback string
	token    string
	ts       *fakeTailscale
	tail     chan *pipes
	lp       *pipes
	mu       sync.Mutex
	logs     bytes.Buffer
	asked    []string // every address that was to be bound
	stop     context.CancelFunc
	over     chan error
}

func (r *rig) log(format string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintf(&r.logs, format+"\n", a...)
}

func (r *rig) logged() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.logs.String()
}

// store is a new store, made once: to make its tables takes a second.
var store struct {
	once sync.Once
	b    []byte
	err  error
}

func emptyStore(t *testing.T) []byte {
	t.Helper()
	store.once.Do(func() {
		p := filepath.Join(t.TempDir(), "host.db")
		db, err := ledger.Open(p)
		if err == nil {
			err = db.Close()
		}
		if store.err = err; err == nil {
			store.b, store.err = os.ReadFile(p)
		}
	})
	if store.err != nil {
		t.Fatal(store.err)
	}
	return store.b
}

// start runs a whole host with a fake tmux, a shell of its own and the tailnet ts.
func start(t *testing.T, ts *fakeTailscale, with ...func(*Options)) *rig {
	t.Helper()
	tmp := t.TempDir()
	r := &rig{t: t, dir: filepath.Join(tmp, "state"), ts: ts, tail: make(chan *pipes, 1), over: make(chan error, 1)}
	tmux, sh := filepath.Join(tmp, "tmux"), filepath.Join(tmp, "sh")
	testexec.WriteScript(t, tmux, "#!/bin/sh\necho 'no server running on /x' >&2\nexit 1\n")
	testexec.WriteScript(t, sh, "#!/bin/sh\nexit 0\n")
	up := make(chan string, 1)
	o := Options{Dir: r.dir, Log: r.log, every: 5 * time.Millisecond, started: func(a string) { up <- a },
		desk: func(m *desk.Manager) {
			m.Tmux, m.Shell, m.Home, m.SystemdRun = tmux, sh, tmp, ""
			m.ClaudeDir, m.AgyDir = filepath.Join(tmp, "claude"), filepath.Join(tmp, "agy")
		},
		listen: func(ctx context.Context, addr string) (net.Listener, error) {
			r.mu.Lock()
			r.asked = append(r.asked, addr)
			r.mu.Unlock()
			if strings.HasPrefix(addr, "127.0.0.1:") {
				return new(net.ListenConfig).Listen(ctx, "tcp", addr)
			}
			a, err := net.ResolveTCPAddr("tcp", addr)
			if err != nil {
				return nil, err
			}
			p := &pipes{addr: a, conns: make(chan net.Conn), done: make(chan struct{})}
			r.tail <- p
			return p, nil
		}}
	if ts != nil {
		o.Tailscale = ts
	}
	for _, w := range with {
		w(&o)
	}
	if err := errors.Join(os.MkdirAll(o.Dir, 0o700), os.WriteFile(filepath.Join(o.Dir, "host.db"), emptyStore(t), 0o600)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.over <- Run(ctx, o) }()
	t.Cleanup(func() {
		cancel()
		if err := <-r.over; err != nil {
			t.Errorf("the host ended with %v", err)
		}
	})
	select {
	case r.loopback = <-up:
	case err := <-r.over:
		r.over <- nil
		t.Fatalf("the host did not start: %v\n%s", err, r.logged())
	}
	var err error
	if r.token, err = Token(r.dir); err != nil {
		t.Fatal(err)
	}
	return r
}

// request asks over the tailnet from an address, or over loopback when from is "".
func (r *rig) request(ctx context.Context, from, method, path, body string, head ...string) (*http.Response, error) {
	c, base := http.DefaultClient, "http://"+r.loopback
	if from != "" {
		if r.lp == nil {
			r.lp = <-r.tail
		}
		p := r.lp
		c = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(context.Context, string, string) (net.Conn, error) { return p.dial(from) }}}
		base = "http://" + p.addr.String()
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(head); i += 2 {
		if req.Header.Set(head[i], head[i+1]); head[i] == "Host" {
			req.Host = head[i+1]
		}
	}
	return c.Do(req)
}

func (r *rig) do(from, method, path, body string, head ...string) (int, string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, err := r.request(ctx, from, method, path, body, head...)
	if err != nil {
		r.t.Fatalf("%s %s from %q: %v", method, path, from, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (r *rig) owner(method, path, body string) (int, string) {
	r.t.Helper()
	return r.do("", method, path, body, "Authorization", "Bearer "+r.token)
}

// change is `fleetdesk host allow|deny|forget`.
func (r *rig) change(op, device string) {
	r.t.Helper()
	if code, b := r.owner("POST", "/v1/access", fmt.Sprintf(`{"op":%q,"device":%q}`, op, device)); code != 200 {
		r.t.Fatalf("%s %s: %d %s", op, device, code, b)
	}
}

func until(t *testing.T, what string, is func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); !is(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}
