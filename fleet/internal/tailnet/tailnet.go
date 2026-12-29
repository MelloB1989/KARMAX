// Package tailnet says who is calling over Tailscale: tailscaled's LocalAPI
// WhoIs maps a peer's address to its node and the login that owns it. That
// is the identity fleetd's tailnet listener trusts; there is no token.
package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Who is the person behind a tailnet address.
type Who struct {
	Login string `json:"login"` // you@example.com; empty for a tagged device
	Name  string `json:"name"`  // display name
	Node  string `json:"node"`  // the machine, e.g. laptop.tailnet.ts.net
	// StableID is the node's Tailscale id, which a rename does not change:
	// what a device tag binds.
	StableID string `json:"stable_id"`
	// Shared is a machine of another tailnet, shared into this one.
	Shared bool `json:"shared,omitempty"`
}

// ErrNotPeer is an address tailscaled does not know: not a tailnet peer.
var ErrNotPeer = errors.New("not a tailnet peer")

// Local asks tailscaled over its LocalAPI socket, and remembers each answer
// for a minute: a node's owner does not change between two requests.
type Local struct {
	Socket string
	// Addr and Token are the macOS app's LocalAPI, on a loopback port
	// instead of a socket.
	Addr, Token string
	// Resolve finds Addr and Token: before the first request, and again after a failed connection or a 401/403.
	Resolve  func() (addr, token string, ok bool)
	resolved bool
	hc       *http.Client
	mu       sync.Mutex
	seen     map[string]seen
}

// MacApp is the macOS Tailscale app's LocalAPI, found again when the app restarts on a new port or token.
func MacApp() *Local {
	return &Local{Resolve: func() (string, string, bool) {
		port, tok, ok := macAppLocalAPI()
		if !ok {
			return "", "", false
		}
		return "127.0.0.1:" + strconv.Itoa(port), tok, true
	}}
}

// errNoApp is a resolver that found no LocalAPI: the app is not running, or its files are unreadable.
var errNoApp = errors.New("the Tailscale app's LocalAPI was not found")

const localAPIHost = "local-tailscaled.sock"

type seen struct {
	who Who
	at  time.Time
}

const remember = time.Minute

// WhoIs is who is calling from addr (host:port, as http.Request.RemoteAddr).
func (l *Local) WhoIs(ctx context.Context, addr string) (Who, error) {
	ip, _, err := net.SplitHostPort(addr)
	if err != nil {
		return Who{}, err
	}
	l.mu.Lock()
	s, ok := l.seen[ip]
	l.mu.Unlock()
	if ok && time.Since(s.at) < remember {
		return s.who, nil
	}
	return l.WhoIsNow(ctx, addr)
}

// WhoIsNow is WhoIs without what was remembered; its answer is remembered.
func (l *Local) WhoIsNow(ctx context.Context, addr string) (Who, error) {
	ip, _, err := net.SplitHostPort(addr)
	if err != nil {
		return Who{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://"+localAPIHost+"/localapi/v0/whois?addr="+url.QueryEscape(addr), nil)
	if err != nil {
		return Who{}, err
	}
	resp, err := l.do(req)
	if err != nil {
		return Who{}, fmt.Errorf("tailscaled: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Who{}, fmt.Errorf("%s: %w", ip, ErrNotPeer)
	}
	if resp.StatusCode != http.StatusOK {
		return Who{}, fmt.Errorf("tailscaled whois %s: %s", ip, resp.Status)
	}
	var r struct {
		Node struct {
			Name     string
			StableID string
			Tags     []string
			Sharer   int64 // who shared it into this tailnet, for another tailnet's
		}
		UserProfile struct{ LoginName, DisplayName string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return Who{}, fmt.Errorf("tailscaled whois %s: %w", ip, err)
	}
	w := Who{Login: r.UserProfile.LoginName, Name: r.UserProfile.DisplayName, Node: strings.TrimSuffix(r.Node.Name, "."),
		StableID: r.Node.StableID, Shared: r.Node.Sharer != 0}
	// A tagged device belongs to no person ("tagged-devices"): a subnet
	// router or a server, whose traffic may be anyone's.
	if len(r.Node.Tags) > 0 {
		w.Login = ""
	}
	l.mu.Lock()
	if l.seen == nil {
		l.seen = map[string]seen{}
	}
	l.seen[ip] = seen{w, time.Now()}
	l.mu.Unlock()
	return w, nil
}

// do sends req to the LocalAPI; after a failed connection or a 401/403 a resolver's is found again and tried once.
func (l *Local) do(req *http.Request) (*http.Response, error) {
	hc, addr, tok, err := l.endpoint(false)
	if err != nil {
		return nil, err
	}
	resp, err := send(hc, req, addr, tok)
	if l.Resolve == nil || err == nil && resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return resp, err
	}
	hc, addr2, tok2, rerr := l.endpoint(true)
	if rerr != nil || addr2 == addr && tok2 == tok {
		return resp, err
	}
	if resp != nil {
		resp.Body.Close()
	}
	return send(hc, req, addr2, tok2)
}

// Where is the LocalAPI in use: the app's address, else the socket; "" when the app's is not found.
func (l *Local) Where() string {
	_, addr, _, err := l.endpoint(false)
	if err != nil {
		return ""
	}
	if addr != "" {
		return addr
	}
	return l.Socket
}

// endpoint is the client and the LocalAPI's address ("" for the socket) and token; again resolves anew.
func (l *Local) endpoint(again bool) (*http.Client, string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hc == nil {
		l.hc = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: l.dial, IdleConnTimeout: time.Minute}}
	}
	if l.Resolve != nil && (again || !l.resolved) {
		addr, tok, ok := l.Resolve()
		if l.resolved = ok; !ok {
			return nil, "", "", errNoApp
		}
		l.Addr, l.Token = addr, tok
	}
	return l.hc, l.Addr, l.Token, nil
}

// send is req to the app's address, or to the socket when addr is "".
func send(hc *http.Client, req *http.Request, addr, tok string) (*http.Response, error) {
	r := req.Clone(req.Context())
	if addr != "" {
		r.URL.Host, r.Host = addr, localAPIHost
	}
	if tok != "" {
		r.SetBasicAuth("", tok)
	}
	r.Header.Set("Sec-Tailscale", "localapi")
	return hc.Do(r)
}
