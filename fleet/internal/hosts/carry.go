package hosts

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// carrier is the one place where a host's token is attached. It serves one
// host: a request to any other address, a redirect's too, fails here before
// anything is sent. (The short-lived token of the files' LAN route is not a
// host's: it goes only to the certificate the host named, see lookLAN.)
type carrier struct {
	base         *url.URL
	token, agent string
	// here is asked before each request: the address of the very host the
	// credentials were saved for, or an error when this may not be it. It may
	// have no address to give only for a request without credentials. nil for
	// an address that a person or a container gave together with its token.
	here func(ctx context.Context, token bool) (place, error)
	next http.RoundTripper
	stop func() error // why nothing is sent now; nil: never stopped
	// remote: a loopback address is another machine's, at the far end of ssh.
	// single: next has connections to this host only, see way.
	remote, single bool
}

// place is the address of a host, checked for a request.
type place struct {
	netip.Addr
	own  bool   // on this machine: each connection to it is proven, see proveOwner
	also int    // the account that may hold it, besides one's own and root's; 0 for none
	fix  string // what to do when it is another's, with accountHere for that account
}

// maxErrorBody is as much of a refusal as is read.
const maxErrorBody = 1 << 20

func (c *carrier) RoundTrip(req *http.Request) (*http.Response, error) {
	at, err := c.may(req)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	ctx := req.Context()
	at.own = at.own && !c.remote
	if at.IsValid() {
		ctx = context.WithValue(ctx, checkedKey{}, checked{host: req.URL.Host, name: hostPort(req.URL.String()), at: at})
	}
	out := req.Clone(ctx)
	if c.token != "" {
		out.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		out.Header.Set(identity.Header, c.agent)
	}
	if at.IsValid() && req.URL.Scheme == "http" {
		sendTo(out, at.Addr)
	}
	next := c.next
	if at.own && !c.single {
		next = proven(next, at.also)
	}
	if c.single && !at.IsValid() {
		out.Close = true // no later request with a token goes over a connection to an address nobody checked
	}
	resp, err := next.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	resp.Request = req
	if resp.StatusCode < 300 { // a switch to a websocket has its connection as its body
		return resp, nil
	}
	if to, err := resp.Location(); err == nil && !sameOrigin(to, c.base) {
		_ = resp.Body.Close()
		return nil, errors.New("it answered with a redirect to another address, which is not followed")
	}
	if c.token == "" && c.agent == "" {
		return resp, nil
	}
	// What a host says of a request it refused may quote the request.
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	b = []byte(c.hide(string(b)))
	resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	resp.Header.Del("Content-Length")
	resp.Status = c.hide(resp.Status)
	for _, vs := range resp.Header {
		for i := range vs {
			vs[i] = c.hide(vs[i])
		}
	}
	return resp, nil
}

func (c *carrier) may(req *http.Request) (place, error) {
	if c.stop != nil {
		if err := c.stop(); err != nil {
			return place{}, err
		}
	}
	if !sameOrigin(req.URL, c.base) || req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host) {
		return place{}, errors.New("a request to another address than the host's own is not sent")
	}
	if c.here == nil {
		return place{}, nil
	}
	secret := c.token != "" || c.agent != ""
	at, err := c.here(req.Context(), secret)
	if err == nil && secret && !at.IsValid() {
		err = errors.New("the host's address could not be checked: nothing was sent")
	}
	return at, err
}

// checked is the address that a request goes to, checked for this request, in
// place of what a resolver says of its name.
type checked struct {
	host string // as the URL has it
	name string // with its port
	at   place
}

type checkedKey struct{}

// sendTo makes out's connection one to at. The Host header stays the name
// that the person saved. (With https the connection is dialled to at as well,
// see dialTo, under its name, which the certificate has to prove.)
func sendTo(out *http.Request, at netip.Addr) {
	_, port, _ := net.SplitHostPort(hostPort(out.URL.String()))
	if out.Host == "" {
		out.Host = out.URL.Host
	}
	out.URL.Host = net.JoinHostPort(at.String(), port)
	if at.IsLoopback() {
		return // no proxy is asked for it
	}
	if p, err := proxyFor(out); err == nil && p != nil && (p.Scheme == "http" || p.Scheme == "https") {
		// Such a proxy goes where the request line says: that has to be the
		// address, for a name would be looked up once more.
		path := out.URL.EscapedPath()
		if path == "" {
			path = "/"
		}
		out.URL.Opaque = "//" + out.URL.Host + path
	}
}

// dialTo is d's DialContext, to the checked address when the request has one.
// A connection to a host on this machine that is not proven is closed before
// anything is sent over it.
func dialTo(d *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, ok := ctx.Value(checkedKey{}).(checked)
		if ok && strings.EqualFold(addr, c.name) {
			_, port, _ := net.SplitHostPort(addr)
			addr = net.JoinHostPort(c.at.String(), port)
		}
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil || !c.at.own {
			return conn, err
		}
		if err := proveOwner(ctx, conn, c.at); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
}

// minSecret is the shortest credential that hide looks for: a shorter one
// would be found in ordinary words.
const minSecret = 8

// hide is s without the host's credentials.
func (c *carrier) hide(s string) string {
	key := c.agent[strings.LastIndex(c.agent, ":")+1:]
	for _, secret := range []string{c.token, key} {
		if len(secret) >= minSecret {
			s = strings.ReplaceAll(s, secret, "[token]")
		}
	}
	return s
}

// sameOrigin: a and b have one scheme, host and port.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		return map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return a != nil && b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// proxyFor is the proxy the environment names, but for a request that
// carries a credential in clear text only one on this machine (Tailscale's
// userspace mode has one): any other would read it.
func proxyFor(req *http.Request) (*url.URL, error) {
	asked := req
	if c, ok := req.Context().Value(checkedKey{}).(checked); ok { // NO_PROXY names hosts as the person does
		if c.at.own {
			return nil, nil
		}
		u := *req.URL
		u.Host, u.Opaque = c.host, ""
		asked = &http.Request{Method: req.Method, URL: &u, Header: req.Header}
	}
	p, err := proxyFromEnv(asked)
	if err != nil || p == nil || req.URL.Scheme == "https" || req.Header.Get("Authorization") == "" && req.Header.Get(identity.Header) == "" {
		return p, err
	}
	h := p.Hostname()
	if ip, err := netip.ParseAddr(h); err == nil && ip.Unmap().IsLoopback() || strings.EqualFold(h, "localhost") {
		return p, nil
	}
	return nil, nil
}

// proxyFromEnv is http.ProxyFromEnvironment, which reads it once (tests replace it).
var proxyFromEnv = http.ProxyFromEnvironment

// carry is next for c's host alone, with its credentials.
func (c *Conn) carry(next http.RoundTripper) http.RoundTripper {
	base, err := url.Parse(c.Base)
	if err != nil || base.Host == "" {
		base = nil // nothing is its address
	}
	here := c.here
	if c.bare {
		here = func(_ context.Context, token bool) (place, error) {
			if token {
				return place{}, &heldBack{StateDenied, "no token goes to an address that no saved host has"}
			}
			return place{}, nil
		}
	} else if here == nil && c.Tailnet != "" {
		here = savedGuard(c)
	} else if here == nil && c.Fleetd {
		here = fleetdGuard(c.Base)
	}
	ts := &carrier{base: base, token: c.Token, agent: c.Agent, here: here, next: next, stop: c.stop, remote: c.remote, single: c.way != nil}
	if c.lan == nil || base == nil {
		return ts
	}
	return &lanWay{p: c.lan, base: base, tailscale: ts, creds: c.Token != "" || c.Agent != ""}
}

// over is the connections that c's requests use: its own, else t.
func (c *Conn) over(t http.RoundTripper) http.RoundTripper {
	if c.way != nil {
		return c.way
	}
	return t
}

// HTTP is a client for c's host and no other: it attaches c's token itself,
// and has no time limit of its own.
func (c *Conn) HTTP() *http.Client {
	n := *c
	n.Agent = "" // some routes serve a person only
	return n.AgentHTTP()
}

// AgentHTTP is HTTP that also says which agent calls, in an agent's container.
func (c *Conn) AgentHTTP() *http.Client { return &http.Client{Transport: c.carry(c.over(deskHTTP()))} }
