package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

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
	tailnet bool // fleet.yaml has a tailnet listener, so tailscaled is to be there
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
	n := &Names{tailnet: cfg.Tailnet != nil, listens: []listens{{"api", cfg.Listen}, {"relay", cfg.RelayListen}, {"otlp", cfg.OTLPListen}, {"tailnet", listen}, {"files", files}},
		host: newHost(listen, self), given: cfg.OwnNames(), logf: log.Printf, told: map[string]int{}, seen: map[string]struct{}{}}
	if h, err := os.Hostname(); err == nil && h != "" {
		h = strings.ToLower(strings.TrimSuffix(h, "."))
		short, _, _ := strings.Cut(h, ".")
		n.machine = slices.Compact([]string{h, short})
	}
	return n
}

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
// done with them. A token changes nothing: no listener is out of a browser's
// reach, also not one on the loopback or a container bridge.
func (n *Names) Only(listener string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.takes(r) {
			h.ServeHTTP(w, r)
			return
		}
		// The answer lists no names: whoever asked by another one may read it. The log does.
		name := clip(r.Host)
		if n.tailnet && n.host.peer(r.Context()).DNSName == "" {
			n.tell(listener, "unknown", name, "%s: cannot tell yet whether %q is this machine's name: tailscaled does not say it. These work: %s", listener, name, n.works(r.Context(), listener))
			n.refuse(w, r, listener, http.StatusServiceUnavailable, fmt.Errorf("fleetd cannot tell yet whether %q is its name, as tailscaled does not answer: try again. If this is a name of yours for it, add it under names: in fleet.yaml", name))
			return
		}
		n.tell(listener, "refused", name, "%s: refused: fleetd does not answer to %q. These work: %s. If it is a name of yours for fleetd, add it under names: in fleet.yaml", listener, name, n.works(r.Context(), listener))
		n.refuse(w, r, listener, http.StatusForbidden, fmt.Errorf("fleetd does not answer to %q. Use this machine's Tailscale name, http://<name>:%s. If this is a name of yours for it, add it under names: in fleet.yaml", name, n.port(listener)))
	})
}

// notInstalled is what an install line under another name gets: a script that
// says why nothing is installed, and fails. curl -f shows no body of a 403.
// It is the same bytes for everybody: a shell runs it, so nothing of the
// request may ever be in it, and nothing of fleetd's.
const (
	notInstalledWhy = "Nothing was installed: the server does not answer to this address. Use the name that Tailscale has for the machine, or add this address under names: in fleet.yaml. If Tailscale has only just started there, try again."
	notInstalledSh  = "echo '" + notInstalledWhy + "' >&2\nexit 1\n"
	notInstalledPs1 = "throw '" + notInstalledWhy + "'\n"
)

// notInstalled is keyed by the request as it was sent: no other spelling of a path is one of these.
// A folder of customize.yaml's files: is not here: the answer would tell anybody which folders there are.
var notInstalled = map[string]string{"/install.sh": notInstalledSh, "/install.ps1": notInstalledPs1}

// refuse answers a request to another name.
func (n *Names) refuse(w http.ResponseWriter, r *http.Request, listener string, code int, err error) {
	script, ok := notInstalled[r.RequestURI]
	if !ok || r.Method != http.MethodGet || listener != "tailnet" { // the listener that has the installers
		writeErr(w, code, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, script)
}

// port is the port a listener is called at, 7878 when its address does not say.
func (n *Names) port(listener string) string {
	for _, l := range n.listens {
		if _, p, err := net.SplitHostPort(l.addr); l.name == listener && err == nil && p != "" && p != "0" {
			return p
		}
	}
	return "7878"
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
	if n.tailnet && self == "" {
		line += "; and this machine's MagicDNS name, which tailscaled does not say now"
	}
	var out []string
	for _, l := range n.listens {
		if l.addr == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s (%s) answers to: %s", l.name, l.addr, line))
	}
	return out
}

// Try asks each listener's check by the name as, which may have a port, and
// says for each whether it is served. The requests are real ones, each to a
// loopback listener of its own with nothing behind the check.
func (n *Names) Try(as string) (says []string, ok bool, err error) {
	if as == "" || strings.ContainsFunc(as, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
		return nil, false, fmt.Errorf("%q: want NAME or NAME:PORT", as)
	}
	ok = true
	for _, l := range n.listens {
		if l.addr == "" {
			continue
		}
		code, err := n.try(l.name, as)
		if err != nil {
			return says, false, err
		}
		word := "served"
		if code != http.StatusNoContent {
			word, ok = fmt.Sprintf("refused (%d)", code), false
		}
		says = append(says, fmt.Sprintf("%s (%s) at %q: %s", l.name, l.addr, as, word))
	}
	return says, ok, nil
}

func (n *Names) try(listener, as string) (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	s := &http.Server{Handler: n.Only(listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))}
	go func() { _ = s.Serve(ln) }()
	defer s.Close()
	c, err := net.DialTimeout("tcp", ln.Addr().String(), 5*time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	// Written by hand: an http.Client would change some names.
	if _, err := fmt.Fprintf(c, "GET /healthz HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", as); err != nil {
		return 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
