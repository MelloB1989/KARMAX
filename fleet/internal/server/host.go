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

	mu     sync.Mutex
	self   tailnet.Peer  // as tailscaled last said
	learnt time.Time     // when it last said the machine's name
	asked  time.Time     // when the last question began that is over
	under  chan struct{} // the question under way, closed when it is over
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

// askGap is the least time between two questions to tailscaled, however many
// requests want one; askFor is how long one may take.
const askGap, askFor = time.Second, 2 * time.Second

// peer is the machine on the tailnet as it is known: asked again once a
// minute, without a wait. Until its name is known, a request in five seconds waits.
func (h *host) peer(ctx context.Context) tailnet.Peer {
	h.mu.Lock()
	self, known, since := h.self, !h.learnt.IsZero(), time.Since(h.asked)
	if h.ask != nil && known && time.Since(h.learnt) > time.Minute && since > 5*time.Second {
		h.question()
	}
	h.mu.Unlock()
	if h.ask == nil || known || since < 5*time.Second {
		return self
	}
	return h.fresh(ctx, 0)
}

// fresh is the machine as tailscaled says it now: its last answer when that
// is not older than age, or that to a question put after this call. Many at
// once share one. While tailscaled does not answer, what it last said.
func (h *host) fresh(ctx context.Context, age time.Duration) tailnet.Peer {
	from := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for h.ask != nil && time.Since(h.learnt) > age && h.asked.Before(from) {
		done := h.question()
		h.mu.Unlock()
		select {
		case <-done:
			h.mu.Lock()
		case <-ctx.Done():
			h.mu.Lock()
			return h.self
		}
	}
	return h.self
}

// question is the question under way, or a new one, askGap after the last. h.mu is held.
func (h *host) question() <-chan struct{} {
	if h.under != nil {
		return h.under
	}
	done, wait := make(chan struct{}), askGap-time.Since(h.asked)
	h.under = done
	go func() {
		time.Sleep(wait)
		at := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), askFor)
		defer cancel()
		p, err := h.ask(ctx)
		h.mu.Lock()
		defer h.mu.Unlock()
		if err == nil {
			if p.DNSName != "" {
				h.learnt = at
			} else { // tailscaled is still starting: the name it last said stands
				p.DNSName = h.self.DNSName
			}
			h.self = p
		}
		h.asked, h.under = at, nil
		close(done)
	}()
	return done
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
//
// Before it says no, tailscaled is asked for this request, when its last
// answer is older than three seconds: Tailscale may just have come up, or the
// machine have a new name.
func (h *host) named(r *http.Request) bool {
	name := hostName(r)
	is := func(self tailnet.Peer) bool {
		if ip, err := netip.ParseAddr(name); err == nil {
			return ip.Unmap() == h.listen || self.Has(name)
		}
		dns := strings.ToLower(self.DNSName)
		short, _, _ := strings.Cut(dns, ".")
		return name != "" && (name == dns || name == short)
	}
	return is(h.peer(r.Context())) || is(h.fresh(r.Context(), 3*time.Second))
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
