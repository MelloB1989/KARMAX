package hosts

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/lan"
)

// lanBox is a host's local listener on loopback: TLS 1.3 with its own key,
// taking only the device keys it knows.
type lanBox struct {
	device string // the Tailscale device id it names itself by (GET /v1/about)
	addr   string
	keyID  string
	known  sync.Map // device KeyIDs
	open   atomic.Bool
	mu     sync.Mutex
	reqs   []*http.Request
}

// served is how many requests came, besides the checks of a pick or a probe.
func (l *lanBox) served() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.reqs {
		if r.URL.Path != "/v1/whoami" && r.URL.Path != "/v1" && r.URL.Path != fleetapi.PathAbout {
			n++
		}
	}
	return n
}

// all is how many requests came, every one.
func (l *lanBox) all() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.reqs)
}

func (l *lanBox) heads() []http.Header {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []http.Header
	for _, r := range l.reqs {
		out = append(out, r.Header)
	}
	return out
}

func newLANBox(t *testing.T, h http.HandlerFunc) *lanBox {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	l := &lanBox{device: "n1"}
	l.open.Store(true)
	if l.keyID, err = lan.KeyID(&key.PublicKey); err != nil {
		t.Fatal(err)
	}
	cert, err := lan.Certificate(key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	known := func(id string) bool { _, ok := l.known.Load(id); return ok && l.open.Load() }
	ln := lan.NewListener(inner, lan.ServerTLS(cert, known), lan.Limits{})
	l.addr = ln.Addr().String()
	lanTestAddr(t, l.addr)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.reqs = append(l.reqs, r.Clone(r.Context()))
		l.mu.Unlock()
		if r.URL.Path == fleetapi.PathAbout { // which host this is, as the pick asks
			_ = json.NewEncoder(w).Encode(fleetapi.About{Version: "1", Device: l.device})
			return
		}
		if h != nil {
			h(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(fleetapi.DeskList{Host: "lan", Version: "1"})
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return l
}

// lanTailnet is a saved host on the made-up tailnet that offers the local
// network at the addresses addrs() names, under key keyID(); it lets in the
// device keys given to it into each of trust.
type lanTailnet struct {
	b     *Book
	id    string
	ts    *box // the host over Tailscale
	given atomic.Int32
}

func newLANTailnet(t *testing.T, keyID func() string, addrs func() []string, trust ...*lanBox) *lanTailnet {
	t.Helper()
	b := emptyBook(t)
	quiet(t)
	lt := &lanTailnet{b: b}
	plain := desk("", "")
	lt.ts = newBox(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == fleetapi.PathAbout:
			_, _ = io.WriteString(w, `{"version":"1","lan":1}`)
		case r.URL.Path == fleetapi.PathLANKey && r.Method == http.MethodPut:
			var k fleetapi.LANKey
			_ = json.NewDecoder(r.Body).Decode(&k)
			_, id, err := lan.ParseDeviceKey(k.Key)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, l := range trust {
				l.known.Store(id, true)
			}
			lt.given.Add(1)
			_ = json.NewEncoder(w).Encode(fleetapi.LANKeyGiven{Key: id})
		case r.URL.Path == fleetapi.PathLAN:
			_ = json.NewEncoder(w).Encode(fleetapi.LANInfo{Version: 1, Addrs: addrs(), Key: keyID()})
		default:
			plain(w, r)
		}
	})
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": lt.ts})
	st, err := b.Add(soon(t), Host{URL: atA})
	if err != nil {
		t.Fatal(err)
	}
	lt.id = st.ID
	if st := b.Check(soon(t), lt.id); st.State != StateUp {
		t.Fatalf("check: %+v", st)
	}
	return lt
}

func (lt *lanTailnet) conn(t *testing.T) *Conn {
	t.Helper()
	c, err := lt.b.Conn(lt.id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// tsSaw is how many requests for path reached the host over Tailscale.
func (lt *lanTailnet) tsSaw(path string) int {
	lt.ts.mu.Lock()
	defer lt.ts.mu.Unlock()
	n := 0
	for _, p := range lt.ts.paths {
		if p == path {
			n++
		}
	}
	return n
}

func fixedNet(t *testing.T, s *atomic.Value) {
	t.Helper()
	s.Store("192.0.2.10/24")
	old := lanIfaces
	lanIfaces = func() ([]net.Addr, error) {
		_, n, _ := net.ParseCIDR(s.Load().(string))
		return []net.Addr{n}, nil
	}
	t.Cleanup(func() { lanIfaces = old })
}

func noAuth(t *testing.T, l *lanBox) {
	t.Helper()
	for _, h := range l.heads() {
		for _, k := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Fleet-Agent"} {
			if h.Get(k) != "" {
				t.Fatalf("%s went the local way: %v", k, h)
			}
		}
	}
}

func TestLANIsPreferredAndItsKeyIsKeptBesideTheHosts(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, nil)
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	fi, err := os.Stat(filepath.Join(lt.b.lanKeyDir(lt.id), lan.KeyFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(lt.b.dir, hostsJSON)); err != nil {
		t.Fatal("the key is not beside the saved hosts:", err)
	}
	h, _ := lt.b.saved(lt.id)
	if !h.LAN.usable() || h.LAN.Key != l.keyID || h.LAN.Given == "" || lt.given.Load() != 1 {
		t.Fatalf("saved: %+v, given %d", h.LAN, lt.given.Load())
	}
	c := lt.conn(t)
	var d fleetapi.DeskList
	start := time.Now()
	if err := c.Do("GET", fleetapi.PathDesk, nil, &d); err != nil || d.Host != "lan" {
		t.Fatalf("%v %+v", err, d)
	}
	if time.Since(start) > 2*time.Second || l.served() != 1 || lt.tsSaw(fleetapi.PathDesk) != 0 || c.Way() != WayLAN {
		t.Fatalf("lan %d, tailscale %d, way %q", l.served(), lt.tsSaw(fleetapi.PathDesk), c.Way())
	}
	// Renewed at each contact over Tailscale; the key is given only once.
	lanRenew = 0
	t.Cleanup(func() { lanRenew = 10 * time.Minute })
	lt.b.Check(soon(t), lt.id)
	if lt.given.Load() != 1 {
		t.Fatal("the key was given again:", lt.given.Load())
	}
	noAuth(t, l)
	// A token or an agent's key goes over Tailscale only, and so does the request.
	c = lt.conn(t)
	c.Token = "tok-a"
	before := l.served()
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil || l.served() != before {
		t.Fatalf("%v, lan %d", err, l.served())
	}
	// Even one that the caller puts on the request itself is taken off.
	c = lt.conn(t)
	req, _ := http.NewRequest("GET", c.Base+fleetapi.PathDesk, nil)
	req.Header.Set("Authorization", "Bearer tok-b")
	resp, err := c.HTTP().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if l.served() != before+1 {
		t.Fatal("not the local way:", l.served())
	}
	noAuth(t, l)
}

func TestLANAnotherKeyAtTheAddressIsNotTheHost(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	real := newLANBox(t, nil)
	other := newLANBox(t, nil) // another fleetd, at the address the host named, which knows this device too
	lt := newLANTailnet(t, func() string { return real.keyID }, func() []string { return []string{other.addr} }, real, other)
	c := lt.conn(t)
	var d fleetapi.DeskList
	if err := c.Do("GET", fleetapi.PathDesk, nil, &d); err != nil {
		t.Fatal(err)
	}
	if other.all() != 0 || real.all() != 0 || lt.tsSaw(fleetapi.PathDesk) != 1 || d.Host != "h" {
		t.Fatalf("other %d, tailscale %d, %+v", other.served(), lt.tsSaw(fleetapi.PathDesk), d)
	}
	if c.Way() != WayTailnet {
		t.Fatal("way:", c.Way())
	}
	if st := lt.b.Check(soon(t), lt.id); st.Name != "box-a" || st.Way != WayTailnet || other.all() != 0 {
		t.Fatalf("%+v, other %d", st, other.served())
	}
}

func TestLANRedirectIsNotFollowed(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	target := newBox(t, nil)
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/desk", http.StatusFound)
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	c := lt.conn(t)
	err := c.Do("GET", fleetapi.PathDesk, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "redirect") || target.requests() != 0 || l.served() != 1 {
		t.Fatalf("%v, target %d", err, target.requests())
	}
}

func TestLANAsksNoProxy(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	proxy := newBox(t, nil)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("ALL_PROXY", proxy.URL)
	l := newLANBox(t, nil)
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	if err := lt.conn(t).Do("GET", fleetapi.PathDesk, nil, nil); err != nil || l.served() != 1 || proxy.requests() != 0 {
		t.Fatalf("%v: lan %d, proxy %d", err, l.served(), proxy.requests())
	}
	if lanTransport(nil, "").Proxy != nil {
		t.Fatal("the local way's transport has a proxy")
	}
}

func TestLANPicksAgainWhenTheNetworkChanges(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, nil)
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	l.open.Store(false) // it does not take this device yet: the handshake fails
	c := lt.conn(t)
	for range 2 {
		if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if l.served() != 0 || lt.tsSaw(fleetapi.PathDesk) != 2 || c.Way() != WayTailnet {
		t.Fatalf("lan %d, tailscale %d", l.served(), lt.tsSaw(fleetapi.PathDesk))
	}
	l.open.Store(true)
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil || l.served() != 0 {
		t.Fatal("picked again on the same network:", err, l.served())
	}
	network.Store("10.0.0.7/24")
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil || l.served() != 1 || c.Way() != WayLAN {
		t.Fatalf("%v: lan %d, way %q", err, l.served(), c.Way())
	}
}

func TestLANCutHalfWay(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/whoami" {
			_, _ = io.WriteString(w, `{"scope":"full"}`)
			return
		}
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = c.Close() // the line is cut after the request came
		}
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	c := lt.conn(t)
	err := c.Do("POST", "/v1/tell", map[string]string{"text": "once"}, nil)
	if err == nil || l.served() != 1 || lt.tsSaw("/v1/tell") != 0 {
		t.Fatalf("a POST was sent again: %v, lan %d, tailscale %d", err, l.served(), lt.tsSaw("/v1/tell"))
	}
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil {
		t.Fatal(err)
	}
	// (net/http itself may send a GET once more on a fresh connection first.)
	if l.served() < 2 || lt.tsSaw(fleetapi.PathDesk) != 1 {
		t.Fatalf("a GET was not sent again: lan %d, tailscale %d", l.served(), lt.tsSaw(fleetapi.PathDesk))
	}
	// A failure on the way drops the pick: the next request picks anew.
	before := l.served()
	_ = c.Do("GET", fleetapi.PathDesk, nil, nil)
	if l.served() <= before || lt.tsSaw(fleetapi.PathDesk) != 2 {
		t.Fatal("no new pick after a failure")
	}
}

func TestLANOffTakesTheKeyOut(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, nil)
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	if err := lt.b.LAN(soon(t), lt.id, false); err != nil {
		t.Fatal(err)
	}
	deleted := lt.tsSaw(fleetapi.PathLANKey) == 2 // given, then taken out
	h, _ := lt.b.saved(lt.id)
	if !deleted || h.LAN == nil || !h.LAN.Off {
		t.Fatalf("%v %+v", deleted, h.LAN)
	}
	lanRenew = 0
	t.Cleanup(func() { lanRenew = 10 * time.Minute })
	lt.b.Check(soon(t), lt.id)
	if err := lt.conn(t).Do("GET", fleetapi.PathDesk, nil, nil); err != nil || l.served() != 0 {
		t.Fatalf("%v, lan %d", err, l.served())
	}
	if h, _ := lt.b.saved(lt.id); !h.LAN.Off {
		t.Fatal("turned on again by itself")
	}
}

// lanTestAddrs are loopback addresses that the tests' hosts listen on, which
// a pick may dial as if they were private ones.
var lanTestAddrs sync.Map

// lanTestAddr lets a pick dial addr, a test's host on loopback.
func lanTestAddr(t *testing.T, addr string) {
	t.Helper()
	lanTestAddrs.Store(addr, true)
	t.Cleanup(func() { lanTestAddrs.Delete(addr) })
}

func init() {
	lanAddrOK = func(a string) bool { _, ok := lanTestAddrs.Load(a); return ok || privateV4(a) }
}
