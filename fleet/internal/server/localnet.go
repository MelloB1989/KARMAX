package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/lan"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// The local network (docs/FLEET-LAN.md): the whole API on a private address
// beside Tailscale, TLS 1.3 only. fleetd is known by its key, whose hash an
// admin device learns over Tailscale (GET /v1/lan); the device by the key it
// gave in over Tailscale (PUT /v1/lan/key), kept under its device number.
// Nothing that gives a right goes over the local network: no token, no key,
// no change of access. A request there is the device's with the rights its
// tag has now, through the same code as the Tailscale listener (Tailnet).

// LocalNet is fleetd's side of the local network.
type LocalNet struct {
	// Listen is lan.listen in fleet.yaml.
	Listen string
	// Store is the keys given in, by device number.
	Store *lan.Store
	// Prover asks Tailscale whether a device is still there and its person's.
	Prover *lan.Prover
	// Addrs is where the host may be reached now (LANAddrs and Listen's port).
	Addrs func() []string
	// Limits are the handshakes' limits; zero is the defaults.
	Limits lan.Limits

	cert  tls.Certificate
	keyID string
	conns sync.Map // a connection's remote address: the key id it showed
}

// NewLocalNet is the local network on listen with fleetd's key: the
// certificate names nothing but the key.
func NewLocalNet(listen string, key *ecdsa.PrivateKey, store *lan.Store, ask func(ctx context.Context, device string) (login string, tagged bool, err error)) (*LocalNet, error) {
	cert, err := lan.Certificate(key, time.Now())
	if err != nil {
		return nil, err
	}
	id, err := lan.KeyID(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	l := &LocalNet{Listen: listen, Store: store, Prover: &lan.Prover{Store: store, Ask: ask}, cert: cert, keyID: id}
	l.Addrs = func() []string {
		_, port, _ := net.SplitHostPort(listen)
		if h, _, _ := net.SplitHostPort(listen); h != "" && h != "0.0.0.0" {
			return []string{listen}
		}
		var out []string
		for _, a := range LANAddrs() {
			out = append(out, net.JoinHostPort(a, port))
		}
		return out
	}
	return l, nil
}

// TailscaleAsk is the Prover's question of tailscaled: the device's person,
// and whether it is tagged. Only a running Tailscale that lists peers and not
// this device says it is gone (lan.ErrNoDevice), as does one that lists it
// shared in from another tailnet. Tailscale stopped, logged out or with no
// peers at all says nothing: an error, so the last proof counts.
func TailscaleAsk(status func(ctx context.Context) (*tailnet.Status, error)) func(ctx context.Context, device string) (string, bool, error) {
	return func(ctx context.Context, device string) (string, bool, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		st, err := status(ctx)
		if err != nil {
			return "", false, err
		}
		if !st.Running || len(st.Peers) == 0 {
			return "", false, errTailscaleSilent
		}
		for _, w := range st.People() {
			if w.StableID == device {
				if w.Shared {
					return "", false, lan.ErrNoDevice
				}
				return w.Login, false, nil
			}
		}
		for _, p := range append([]tailnet.Peer{st.Self}, st.Peers...) {
			if p.ID == device {
				return p.Login, len(p.Tags) > 0, nil
			}
		}
		return "", false, lan.ErrNoDevice
	}
}

// errTailscaleSilent: tailscaled answers, but is not up or lists no peer.
var errTailscaleSilent = errors.New("Tailscale is not running, or lists no device")

// Listener is fleetd's local listener on inner: TLS 1.3 with a client key
// given in, handshakes limited per address and in time. Each connection is
// kept by its key until it closes.
func (l *LocalNet) Listener(inner net.Listener) net.Listener {
	known := func(id string) bool { _, ok := l.Store.ByKey(id); return ok }
	return &localListener{Listener: lan.NewListener(inner, lan.ServerTLS(l.cert, known), l.Limits), l: l}
}

type localListener struct {
	net.Listener
	l *LocalNet
}

func (ll *localListener) Accept() (net.Conn, error) {
	for {
		c, err := ll.Listener.Accept()
		if err != nil {
			return nil, err
		}
		tc, ok := c.(*tls.Conn)
		if !ok {
			_ = c.Close()
			continue
		}
		cs := tc.ConnectionState()
		id, ok := lan.PeerKeyID(&cs)
		if !ok {
			_ = c.Close()
			continue
		}
		addr := c.RemoteAddr().String()
		ll.l.conns.Store(addr, id)
		return &keyedConn{Conn: c, forget: func() { ll.l.conns.CompareAndDelete(addr, id) }}, nil
	}
}

// keyedConn forgets its key when it closes, a hijacked one (a terminal's websocket) too.
type keyedConn struct {
	net.Conn
	once   sync.Once
	forget func()
}

func (k *keyedConn) Close() error {
	k.once.Do(k.forget)
	return k.Conn.Close()
}

// errLocalRefused is every refusal on the local network: it names nothing.
var errLocalRefused = errors.New("refused")

// device is who holds the connection from addr now: its key given in, and
// still that person's untagged device by Tailscale (or by the last proof
// while Tailscale does not answer).
func (l *LocalNet) device(ctx context.Context, addr string) (lan.Device, error) {
	id, ok := l.conns.Load(addr)
	if !ok {
		return lan.Device{}, errLocalRefused
	}
	d, ok := l.Store.ByKey(id.(string))
	if !ok {
		return lan.Device{}, errLocalRefused
	}
	if err := l.Prover.Check(ctx, d); err != nil {
		return lan.Device{}, err
	}
	return d, nil
}

// WhoIs is the local network's answer to who is behind addr, in Tailscale's
// words, so that Tailnet serves it as it serves the tailnet. A key that is
// not good any more is a device that is not on the tailnet.
func (l *LocalNet) WhoIs(ctx context.Context, addr string) (tailnet.Who, error) {
	d, err := l.device(ctx, addr)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return tailnet.Who{}, err
	}
	if err != nil {
		return tailnet.Who{}, tailnet.ErrNotPeer
	}
	return tailnet.Who{Login: d.Login, Node: d.Node, StableID: d.ID}, nil
}

// localClosed are what the local network never serves: what gives or
// changes rights, and installs and downloads of builds.
func localClosed(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == fleetapi.PathLAN || strings.HasPrefix(p, fleetapi.PathLAN+"/"):
		return true
	case p == fleetapi.PathFilesLAN: // hands out a bearer token: none goes over the local network
		return true
	case strings.HasPrefix(p, fleetapi.PathAccess) && r.Method != http.MethodGet:
		return true
	case strings.HasPrefix(p, "/install") || strings.HasPrefix(p, "/dl/") || p == "/healthz":
		return true
	}
	return false
}

// Handler is the API on the local network: api behind Tailnet, with the
// device of each connection's key in place of Tailscale's word, and the
// tag's rights read again at least every lan.AskEvery.
func (l *LocalNet) Handler(api http.Handler, devices Devices, cfg *config.Tailnet, with ...TailnetOption) http.Handler {
	with = append(with, WithAskAgain(lan.AskEvery), func(c *tailnetCustom) { c.via = wayLAN })
	tn := Tailnet(api, l, devices, cfg, with...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if localClosed(r) {
			writeErr(w, http.StatusNotFound, errors.New("not here"))
			return
		}
		if crossSite(r) {
			writeErr(w, http.StatusForbidden, errLocalRefused)
			return
		}
		if !l.ownAddr(r.Host) { // a name that points here is no address of this host's
			writeErr(w, http.StatusMisdirectedRequest, errLocalRefused)
			return
		}
		if _, err := l.device(r.Context(), r.RemoteAddr); err != nil {
			writeErr(w, http.StatusForbidden, errLocalRefused)
			return
		}
		// The host's own name for what follows (the chat API's check of the name): the address was checked.
		r.Host = cfg.Listen
		tn.ServeHTTP(w, r)
	})
}

// ownAddr says that host is an address fleetd listens on locally.
func (l *LocalNet) ownAddr(host string) bool {
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(h)
	if err != nil || !ip.Is4() {
		return false
	}
	_, want, _ := net.SplitHostPort(l.Listen)
	if port != want {
		return false
	}
	lh, _, _ := net.SplitHostPort(l.Listen)
	if lh != "" && lh != "0.0.0.0" {
		return lh == h
	}
	return ip.IsPrivate()
}

// Info is GET /v1/lan's answer.
func (l *LocalNet) Info() fleetapi.LANInfo {
	return fleetapi.LANInfo{Version: fleetapi.LANVersion, Addrs: append([]string{}, l.Addrs()...), Key: l.keyID}
}

// withLocalNet is ops with the local network.
type withLocalNet struct {
	layer
	l *LocalNet
}

// WithLocalNet is ops with the local network on: GET /v1/lan and the keys.
func WithLocalNet(ops Ops, l *LocalNet) Ops { return withLocalNet{layer: layer{ops}, l: l} }

func localNetOf(ops Ops) *LocalNet {
	w, _ := layerOf[withLocalNet](ops)
	return w.l
}

// tailscaleAdmin is the caller when it is an admin device that Tailscale
// names, over Tailscale, not shared in and not fleetd's own machine.
func tailscaleAdmin(r *http.Request) (*Caller, error) {
	c := callerOf(r)
	if c == nil || c.Role != string(fleetapi.RoleAdmin) || c.Via != "" || c.Shared || c.Own || c.StableID == "" || crossSite(r) {
		return nil, forbidden{errors.New("the local network's keys are given in by an admin device over Tailscale only")}
	}
	return c, nil
}

// lanRoutes registers GET /v1/lan and PUT, DELETE /v1/lan/key.
func lanRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	on := func(r *http.Request) (*LocalNet, *Caller, error) {
		l := localNetOf(ops)
		if l == nil {
			return nil, nil, notFound{errors.New("the local network is off (fleet.yaml lan.listen)")}
		}
		c, err := tailscaleAdmin(r)
		return l, c, err
	}
	route("GET "+fleetapi.PathLAN, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		l, _, err := on(r)
		if err != nil {
			return nil, err
		}
		return l.Info(), nil
	}, fullOnly...)
	route("PUT "+fleetapi.PathLANKey, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		l, c, err := on(r)
		if err != nil {
			return nil, err
		}
		var in fleetapi.LANKey
		if err := body(r, &in); err != nil {
			return nil, err
		}
		spki, id, err := lan.ParseDeviceKey(in.Key)
		if err != nil {
			return nil, badRequest{fmt.Errorf("key: %w", err)}
		}
		now := time.Now().UTC()
		err = l.Store.Give(lan.Device{ID: c.StableID, Login: c.Login, Node: c.Device, Key: id, SPKI: spki, Given: now, Proved: now})
		if errors.Is(err, lan.ErrKeyTaken) {
			return nil, conflict{err}
		}
		if err != nil {
			return nil, err
		}
		return fleetapi.LANKeyGiven{Key: id}, nil
	}, fullOnly...)
	route("DELETE "+fleetapi.PathLANKey, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		l, c, err := on(r)
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, l.Store.Drop(c.StableID)
	}, fullOnly...)
}
