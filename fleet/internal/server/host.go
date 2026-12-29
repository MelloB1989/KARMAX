package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// host is the machine fleetd is on, as a tailnet request may name it or come from it.
type host struct {
	listen netip.Addr
	ask    func(context.Context) (tailnet.Peer, error) // nil: known by its addresses alone
	addrs  func() ([]net.Addr, error)

	mu   sync.Mutex
	self tailnet.Peer // as tailscaled last said
	next time.Time    // when it is asked again
}

// WithHost gives the machine's own tailnet names and addresses, as tailscaled says them.
func WithHost(self func(context.Context) (tailnet.Peer, error)) TailnetOption {
	return func(c *tailnetCustom) { c.self = self }
}

func newHost(listen string, ask func(context.Context) (tailnet.Peer, error)) *host {
	h := &host{ask: ask, addrs: net.InterfaceAddrs}
	if ap, err := netip.ParseAddrPort(listen); err == nil {
		h.listen = ap.Addr().Unmap()
	}
	return h
}

// peer is the machine on the tailnet, asked once a minute; while tailscaled does not answer, what it last said.
func (h *host) peer(ctx context.Context) tailnet.Peer {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ask == nil || time.Now().Before(h.next) {
		return h.self
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	p, err := h.ask(ctx)
	if err != nil {
		h.next = time.Now().Add(5 * time.Second)
		return h.self
	}
	h.next = time.Now().Add(time.Minute)
	if p.DNSName == "" { // tailscaled is still starting: the name it last said stands
		p.DNSName, h.next = h.self.DNSName, time.Now().Add(5*time.Second)
	}
	h.self = p
	return p
}

// made says a request came from this machine itself. Whatever runs on it,
// each chat session too, would pass for the machine's owner. When that cannot
// be told, it did.
func (h *host) made(r *http.Request, wh tailnet.Who) bool {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return true
	}
	ip := ap.Addr().Unmap().WithZone("")
	self := h.peer(r.Context())
	if ip == h.listen || ip.IsLoopback() || self.Has(ip.String()) || self.DNSName != "" && strings.EqualFold(strings.TrimSuffix(wh.Node, "."), self.DNSName) {
		return true
	}
	own, err := h.addrs()
	if err != nil {
		return true
	}
	for _, a := range own {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Unmap().WithZone("") == ip {
			return true
		}
	}
	return false
}

// hostName is the name or address in a request's Host: lower case, without port, brackets and the last dot.
func hostName(r *http.Request) string {
	name := r.Host
	if n, _, err := net.SplitHostPort(name); err == nil {
		name = n
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(name, "[]"), "."))
}

// named says a request's Host is this machine: an address of the listener's,
// its MagicDNS name or that name's first label. A web page can have its own
// name lead to fleetd's address, and is then no other site to its browser; it
// cannot have fleetd's.
func (h *host) named(r *http.Request) bool {
	name := hostName(r)
	self := h.peer(r.Context())
	if ip, err := netip.ParseAddr(name); err == nil {
		return ip.Unmap() == h.listen || self.Has(name)
	}
	dns := strings.ToLower(self.DNSName)
	short, _, _ := strings.Cut(dns, ".")
	return name != "" && (name == dns || name == short)
}

var errOwnHost = errors.New("the chat API takes no request from fleetd's own machine: whatever runs there, a chat session too, would pass for its owner. Call it from another device")

// refuse is why the chat API does not take r, whoever sent it.
func (h *host) refuse(r *http.Request, wh tailnet.Who) error {
	if !h.named(r) {
		return fmt.Errorf("the chat API is not at %q: call fleetd by its tailnet address or its MagicDNS name", r.Host)
	}
	if h.made(r, wh) {
		return errOwnHost
	}
	return nil
}

func chatPath(r *http.Request) bool {
	return r.URL.Path == fleetapi.PathChat || strings.HasPrefix(r.URL.Path, fleetapi.PathChat+"/") || r.URL.Path == fleetapi.PathChatProfiles || r.URL.Path == fleetapi.PathChatFolders || attachPath(r)
}
