package server

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Names is what fleetd is called. It answers only to its own names, on every
// listener: any address, localhost, the machine's hostname, its MagicDNS name,
// the names in fleet.yaml's own addresses and URLs, and those under names:.
type Names struct {
	host    *host
	given   []string // fleet.yaml's
	machine []string // the hostname, and its first label
	listens []listens
	logf    func(string, ...any)

	mu   sync.Mutex
	told map[string]int      // names logged, by listener
	seen map[string]struct{} // what was logged
}

// listens is one of fleetd's listeners and its address.
type listens struct{ name, addr string }

// toldMost is how many names a listener logs: callers choose them.
const toldMost = 50

// NewNames is cfg's names; self says the machine's on the tailnet, nil for none.
func NewNames(cfg *config.Config, self func(context.Context) (tailnet.Peer, error)) *Names {
	listen := ""
	if cfg.Tailnet != nil {
		listen = cfg.Tailnet.Listen
	}
	files := cfg.HostFiles.LAN()
	if !cfg.HostFiles.On() {
		files = ""
	}
	n := &Names{listens: []listens{{"api", cfg.Listen}, {"relay", cfg.RelayListen}, {"otlp", cfg.OTLPListen}, {"tailnet", listen}, {"files", files}},
		host: newHost(listen, self), given: cfg.OwnNames(), logf: log.Printf, told: map[string]int{}, seen: map[string]struct{}{}}
	if h, err := os.Hostname(); err == nil && h != "" {
		h = strings.ToLower(strings.TrimSuffix(h, "."))
		short, _, _ := strings.Cut(h, ".")
		n.machine = slices.Compact([]string{h, short})
	}
	return n
}

// tokenListeners are those whose callers show a token, from containers and
// other hosts too, by names fleetd cannot all know.
var tokenListeners = []string{"api", "relay", "otlp"}

// takes says r is addressed to fleetd. An address cannot be anybody else's
// name, and a request with no name at all (HTTP/1.0, a listen of :7878) has
// none to be wrong.
func (n *Names) takes(r *http.Request) bool {
	name := hostName(r)
	if _, err := netip.ParseAddr(name); err == nil || name == "" || name == "localhost" {
		return true
	}
	return slices.Contains(n.given, name) || slices.Contains(n.machine, name) || n.host.named(r)
}

// Only is h for requests addressed to fleetd, checked before anything else is
// done with them. On a listener of tokens, a request that brings one is
// judged by it, and its name only logged: refusing it could stop the fleet.
func (n *Names) Only(listener string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.takes(r) {
			h.ServeHTTP(w, r)
			return
		}
		name := clip(r.Host)
		if slices.Contains(tokenListeners, listener) && r.Header.Get("Authorization") != "" {
			n.tell(listener, "served", name, "%s: a request with a token to %q, which is none of fleetd's names: served; add it to names: in fleet.yaml if it is one", listener, name)
			h.ServeHTTP(w, r)
			return
		}
		if n.host.ask != nil && n.host.peer(r.Context()).DNSName == "" {
			err := fmt.Errorf("fleetd cannot tell yet whether %q is its name, as tailscaled does not say this machine's: try again, or use %s", name, n.works(r.Context(), listener))
			n.tell(listener, "unknown", name, "%s: %v", listener, err)
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		err := fmt.Errorf("fleetd is not at %q: use %s (or add the name to names: in fleet.yaml)", name, n.works(r.Context(), listener))
		n.tell(listener, "refused", name, "%s: refused: %v", listener, err)
		writeErr(w, http.StatusForbidden, err)
	})
}

// works is the names to call a listener by.
func (n *Names) works(ctx context.Context, listener string) string {
	out := []string{"an address of its machine"}
	for _, l := range n.listens {
		name, _, _ := net.SplitHostPort(l.addr)
		if ip, err := netip.ParseAddr(name); l.name == listener && err == nil && !ip.IsUnspecified() {
			out[0] = name
		}
	}
	if d := n.host.peer(ctx).DNSName; d != "" {
		out = append(out, d)
	}
	return strings.Join(append(out, n.given...), ", ")
}

// tell logs a name once for each listener and outcome, and no more than toldMost of them.
func (n *Names) tell(listener, what, name, format string, a ...any) {
	key := listener + " " + what + " " + strings.ToLower(name)
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.seen[key]; ok || n.told[listener] > toldMost {
		return
	}
	if n.told[listener]++; n.told[listener] > toldMost {
		n.logf("%s: requests to more than %d other names: no further one is logged", listener, toldMost)
		return
	}
	n.seen[key] = struct{}{}
	n.logf(format, a...)
}

// Says is the names each listener takes, a line for each: fleetd -check prints them.
func (n *Names) Says(ctx context.Context) []string {
	names := append([]string{"any address", "localhost"}, n.machine...)
	self := n.host.peer(ctx).DNSName
	if self != "" {
		short, _, _ := strings.Cut(self, ".")
		names = append(names, strings.ToLower(self), strings.ToLower(short))
	}
	var all []string
	for _, s := range append(names, n.given...) {
		if !slices.Contains(all, s) {
			all = append(all, s)
		}
	}
	line := strings.Join(all, ", ")
	if n.host.ask != nil && self == "" {
		line += "; and this machine's MagicDNS name, which tailscaled does not say now"
	}
	var out []string
	for _, l := range n.listens {
		if l.addr == "" {
			continue
		}
		s := fmt.Sprintf("%s (%s) answers to: %s", l.name, l.addr, line)
		if slices.Contains(tokenListeners, l.name) {
			s += "; to another name only with a token, and logs it"
		}
		out = append(out, s)
	}
	return out
}
