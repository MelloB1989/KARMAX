package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// carrier is the one place where a host's token is attached. It serves one
// host: a request to any other address, a redirect's too, fails here before
// anything is sent. (The short-lived token of the files' LAN route is not a
// host's: it goes only to the certificate the host named, see lookLAN.)
type carrier struct {
	base         *url.URL
	token, agent string
	// here is asked before each request: an error when this may not be the
	// host the token was saved for. nil when nothing can tell.
	here func(ctx context.Context, token bool) error
	next http.RoundTripper
}

// maxErrorBody is as much of a refusal as is read.
const maxErrorBody = 1 << 20

func (c *carrier) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := c.may(req); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	out := req.Clone(req.Context())
	if c.token != "" {
		out.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		out.Header.Set(identity.Header, c.agent)
	}
	resp, err := c.next.RoundTrip(out)
	if err != nil {
		return nil, err
	}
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

func (c *carrier) may(req *http.Request) error {
	if !sameOrigin(req.URL, c.base) || req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host) {
		return errors.New("a request to another address than the host's own is not sent")
	}
	if c.here == nil {
		return nil
	}
	return c.here(req.Context(), c.token != "")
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
	p, err := proxyFromEnv(req)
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
	if here == nil && c.Tailnet != "" {
		here = savedGuard(c)
	}
	return &carrier{base: base, token: c.Token, agent: c.Agent, here: here, next: next}
}

// over is the connections that c's requests use: its own, else t.
func (c *Conn) over(t http.RoundTripper) http.RoundTripper {
	if c.way != nil {
		return c.way
	}
	return t
}

// onTailnet is nil when Tailscale says that this machine is on tailnet now.
func onTailnet(ctx context.Context, tailnet string) error {
	ts, err := Tailscaled()
	if err != nil {
		return fmt.Errorf("nothing was sent: Tailscale does not say which tailnet this is: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := UpStatus(ctx, ts, false)
	if err != nil {
		return fmt.Errorf("nothing was sent: Tailscale does not say which tailnet this is: %w", err)
	}
	if st.Tailnet != tailnet {
		return fmt.Errorf("Tailscale is on tailnet %s now, not %s: nothing was sent", st.Tailnet, tailnet)
	}
	return nil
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
