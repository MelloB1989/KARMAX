package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/lan"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// lanRig is fleetd with the local network on 127.0.0.1, and the tailnet beside it.
type lanRig struct {
	t       *testing.T
	ln      *LocalNet
	tn      http.Handler
	devices *devices
	addr    string
	hits    atomic.Int64 // requests that reached the API
	mu      sync.Mutex
	said    map[string]string // device: the person Tailscale names now ("": gone)
	down    atomic.Bool       // Tailscale does not answer
	now     time.Time
}

func newLANRig(t *testing.T, terminals *bool) *lanRig {
	t.Helper()
	g := &lanRig{t: t, said: map[string]string{"nOP": "op@example.com", "nRAM": "ram@example.com"}, now: time.Now()}
	dir := t.TempDir()
	key, err := lan.LoadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := lan.OpenStore(filepath.Join(dir, "lan-devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.ln, err = NewLocalNet(inner.Addr().String(), key, store, func(_ context.Context, device string) (string, bool, error) {
		if g.down.Load() {
			return "", false, errors.New("tailscaled does not answer")
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		login, ok := g.said[device]
		if !ok || login == "" {
			return "", false, lan.ErrNoDevice
		}
		return login, false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	g.ln.Prover.Now = func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now }
	g.addr = inner.Addr().String()
	ops := WithLocalNet(WithTerminals(WithDesk(&fake{}, termDesk{&fakeDesk{}}), terminals), g.ln)
	api := Handler(ops, termTokens(), nil)
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.hits.Add(1); api.ServeHTTP(w, r) })
	g.devices = tagDevices(t)
	cfg := &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()}
	g.tn = Tailnet(api, tailnetWho, g.devices, cfg)
	self := WithHost(func(context.Context) (tailnet.Peer, error) { return tailnet.Peer{ID: "nSELF"}, nil })
	srv := &http.Server{Handler: g.ln.Handler(counted, g.devices, cfg, self), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(g.ln.Listener(elsewhere{inner})) }()
	t.Cleanup(func() { _ = srv.Close() })
	return g
}

// elsewhere is a listener whose callers seem to come from another machine
// of the local network, 192.0.2.77: from loopback they would be fleetd's own.
type elsewhere struct{ net.Listener }

func (e elsewhere) Accept() (net.Conn, error) {
	c, err := e.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return fromElsewhere{c}, nil
}

type fromElsewhere struct{ net.Conn }

func (f fromElsewhere) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 77), Port: f.Conn.RemoteAddr().(*net.TCPAddr).Port}
}

// deviceKey is a device's own key, and its public half as PUT /v1/lan/key takes it.
func deviceKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k, base64.StdEncoding.EncodeToString(der)
}

// give puts a key in over Tailscale from ip.
func (g *lanRig) give(ip, b64 string) int {
	return tdo(g.t, g.tn, "PUT", fleetapi.PathLANKey, ip, "", `{"key":"`+b64+`"}`).Code
}

// client is a device with key on the local way, that trusts hostKey.
func (g *lanRig) client(key *ecdsa.PrivateKey, hostKey string) *http.Client {
	g.t.Helper()
	conf, err := lan.ClientTLS(key, hostKey)
	if err != nil {
		g.t.Fatal(err)
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: conf, Proxy: nil, ForceAttemptHTTP2: false},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (g *lanRig) do(c *http.Client, method, path, body string) (int, string, error) {
	req, _ := http.NewRequest(method, "https://"+g.addr+path, strings.NewReader(body))
	res, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), nil
}

func TestTheLocalNetworksKeysAreGivenOverTailscaleByAdminsOnly(t *testing.T) {
	t.Parallel()
	g := newLANRig(t, nil)
	_, opKey := deviceKey(t)
	_, ramKey := deviceKey(t)
	if code := g.give(ramIP, ramKey); code != 403 {
		t.Errorf("a guest gave a key in: %d", code)
	}
	if code := g.give(outIP, ramKey); code != 403 {
		t.Errorf("a stranger gave a key in: %d", code)
	}
	if code := g.give(opIP, opKey); code != 200 {
		t.Fatalf("the admin: %d", code)
	}
	if code := g.give(evilIP, opKey); code == 200 { // the same key for another device number
		t.Errorf("another device took the admin's key: %d", code)
	}
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	if code := g.give(opIP, base64.StdEncoding.EncodeToString(der)); code != 400 {
		t.Errorf("an RSA key: %d", code)
	}
	if d, ok := g.ln.Store.Get("nOP"); !ok || d.Login != "op@example.com" {
		t.Errorf("kept %+v %v", d, ok)
	}
	rec := tdo(t, g.tn, "GET", fleetapi.PathLAN, opIP, "", "")
	var info fleetapi.LANInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.Version != 1 || info.Key != g.ln.keyID || len(info.Addrs) != 1 {
		t.Errorf("GET /v1/lan: %d %s", rec.Code, rec.Body)
	}
	if rec := tdo(t, g.tn, "GET", fleetapi.PathLAN, ramIP, "", ""); rec.Code != 403 {
		t.Errorf("a guest read the host's key: %d", rec.Code)
	}
	if rec := local(Handler(WithLocalNet(&fake{}, g.ln), termTokens(), nil), "GET", fleetapi.PathLAN, "full", ""); rec.Code != 403 {
		t.Errorf("the full token: %d %s", rec.Code, rec.Body)
	}
	if rec := tdo(t, g.tn, "DELETE", fleetapi.PathLANKey, opIP, "", ""); rec.Code != 200 {
		t.Errorf("DELETE: %d", rec.Code)
	}
	if _, ok := g.ln.Store.Get("nOP"); ok {
		t.Error("the key stayed")
	}
}

// Attack tests 1, 2, 5, 7, 12 (spec C3).
func TestTheLocalNetworkTakesOnlyAKeyGivenIn(t *testing.T) {
	t.Parallel()
	g := newLANRig(t, nil)
	opKey, opB64 := deviceKey(t)
	ramKey, ramB64 := deviceKey(t)
	stranger, _ := deviceKey(t)
	if code := g.give(opIP, opB64); code != 200 {
		t.Fatal(code)
	}
	// A guest's key, as if it had been given in before its tag was a guest's: refused at the first request.
	spki, id, _ := lan.ParseDeviceKey(ramB64)
	if err := g.ln.Store.Give(lan.Device{ID: "nRAM", Login: "ram@example.com", Key: id, SPKI: spki, Given: time.Now(), Proved: time.Now()}); err != nil {
		t.Fatal(err)
	}

	code, body, err := g.do(g.client(opKey, g.ln.keyID), "GET", "/v1/whoami", "")
	if err != nil || code != 200 || !strings.Contains(body, `"admin"`) {
		t.Fatalf("the admin's device: %d %s %v", code, body, err)
	}
	for _, p := range []struct{ m, p string }{{"GET", fleetapi.PathLAN}, {"PUT", fleetapi.PathLANKey}, {"DELETE", fleetapi.PathLANKey},
		{"POST", fleetapi.PathAccess}, {"GET", "/install.sh"}, {"GET", "/dl/fleetctl-linux-amd64"}} {
		if code, body, _ := g.do(g.client(opKey, g.ln.keyID), p.m, p.p, `{"key":"`+opB64+`"}`); code != 404 || strings.Contains(body, "box-a") {
			t.Errorf("%s %s over the local network: %d %s", p.m, p.p, code, body)
		}
	}
	if code, body, _ := g.do(g.client(ramKey, g.ln.keyID), "GET", "/v1/whoami", ""); code != 403 || body != `{"error":"refused"}`+"\n" {
		t.Errorf("a guest's key: %d %q", code, body)
	}
	before := g.hits.Load()
	if _, _, err := g.do(g.client(stranger, g.ln.keyID), "GET", "/v1/whoami", ""); err == nil {
		t.Error("a key not given in passed the handshake")
	}
	other, _ := deviceKey(t)
	otherID, _ := lan.KeyID(&other.PublicKey)
	if _, _, err := g.do(g.client(opKey, otherID), "GET", "/v1/whoami", ""); err == nil { // another host's key at the address
		t.Error("a certificate of another key was taken")
	}
	noCert := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}}}
	if _, _, err := g.do(noCert, "GET", "/v1/whoami", ""); err == nil { // a browser has no key
		t.Error("no client key passed the handshake")
	}
	if n := g.hits.Load() - before; n != 0 {
		t.Errorf("%d requests reached the API without a good handshake", n)
	}
	// A web page, and a name that points here.
	req, _ := http.NewRequest("GET", "https://"+g.addr+"/v1/whoami", nil)
	req.Header.Set("Origin", "https://evil.example")
	if res, err := g.client(opKey, g.ln.keyID).Do(req); err != nil || res.StatusCode != 403 {
		t.Errorf("Origin: %v %v", res, err)
	}
	req, _ = http.NewRequest("GET", "https://"+g.addr+"/v1/whoami", nil)
	req.Host = "evil.example:" + strings.Split(g.addr, ":")[1]
	if res, err := g.client(opKey, g.ln.keyID).Do(req); err != nil || res.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("a foreign name: %v %v", res, err)
	}
	// The key taken out over Tailscale: the next request is refused, in the handshake.
	tdo(t, g.tn, "DELETE", fleetapi.PathLANKey, opIP, "", "")
	if code, _, err := g.do(g.client(opKey, g.ln.keyID), "GET", "/v1/whoami", ""); err == nil && code == 200 {
		t.Error("a key taken out still works")
	}
}

// Attack tests 3 and 4 (spec C3): the tag, Tailscale's word, and the 7 days.
func TestTheLocalNetworkFollowsTailscalesWord(t *testing.T) {
	t.Parallel()
	g := newLANRig(t, nil)
	opKey, opB64 := deviceKey(t)
	if code := g.give(opIP, opB64); code != 200 {
		t.Fatal(code)
	}
	c := g.client(opKey, g.ln.keyID)
	ok := func(what string, want int) {
		t.Helper()
		c.CloseIdleConnections()
		code, body, err := g.do(c, "GET", "/v1/whoami", "")
		if err == nil && code == want || want == 0 && err != nil {
			return
		}
		t.Errorf("%s: %d %s %v, want %d", what, code, body, err, want)
	}
	ok("now", 200)
	g.down.Store(true)
	g.mu.Lock()
	g.now = g.now.Add(6 * 24 * time.Hour)
	g.mu.Unlock()
	ok("day 6 without Tailscale", 200)
	g.mu.Lock()
	g.now = g.now.Add(2 * 24 * time.Hour)
	g.mu.Unlock()
	ok("day 8 without Tailscale", 403)
	g.down.Store(false)
	g.mu.Lock()
	g.now = g.now.Add(lan.AskEvery + time.Second) // a refusal is kept that long
	g.mu.Unlock()
	ok("Tailscale back", 200)

	g.devices.tag(t, opIP, fleetapi.RoleGuest)
	ok("tag taken to guest", 403)
	g.devices.tag(t, opIP, fleetapi.RoleAdmin)
	ok("tag back", 200)

	g.mu.Lock()
	g.said["nOP"] = "someone@example.org"
	g.now = g.now.Add(lan.AskEvery + time.Second)
	g.mu.Unlock()
	ok("another person's now", 403)
	if _, has := g.ln.Store.Get("nOP"); has {
		t.Error("the key stayed after Tailscale named another person")
	}
	ok("after that", 0) // the key is gone: the handshake fails
}

// Terminals over the local network: only with desk.terminals true.
func TestATerminalOverTheLocalNetworkNeedsTrue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		set *bool
		ok  bool
	}{{nil, false}, {termOn(), true}, {termOff(), false}} {
		g := newLANRig(t, c.set)
		k, b64 := deviceKey(t)
		if code := g.give(opIP, b64); code != 200 {
			t.Fatal(code)
		}
		// Absent: Tailscale would take it, so the refusal says to ask there; false: no way would.
		useTS := c.set == nil
		for _, r := range []struct{ m, p, body string }{
			{"DELETE", "/v1/desk/sh", ""}, {"POST", "/v1/desk", `{"dir":"/home/op/code","command":"bash"}`},
			{"PATCH", "/v1/desk/sh", `{"label":"x"}`}, {"POST", "/v1/desk/sh/tell", `{"from":"mira","text":"ls"}`},
			{"POST", "/v1/desk/paste?session=sh&file=a.txt", "A"}, {"GET", "/v1/desk?lines=5", ""}, {"GET", "/v1/term/desk:sh?mode=type", ""},
		} {
			code, body, err := g.do(g.client(k, g.ln.keyID), r.m, r.p, r.body)
			passed := code < 300 || code == 404 && strings.Contains(body, "no agent") // the fake desk has no tmux behind it
			if r.m == "GET" && r.p == "/v1/desk?lines=5" && code == 200 {
				passed = strings.Contains(body, `"sh"`) // a list without the terminal: refused for it
				if !c.ok && !useTS && !passed {
					continue // false: the list leaves it out on every way
				}
			}
			if err != nil || passed != c.ok || !c.ok && (code == 403 && strings.Contains(body, `"use":"tailscale"`)) != useTS {
				t.Errorf("terminals %v: %s %s: %d %s %v", c.set, r.m, r.p, code, body, err)
			}
		}
		_, about, _ := g.do(g.client(k, g.ln.keyID), "GET", fleetapi.PathAbout, "")
		if strings.Contains(about, `"terminals":1`) != c.ok || strings.Contains(about, `"lan"`) || !strings.Contains(about, `"device":"nSELF"`) {
			t.Errorf("about over the local network, %v: %s", c.set, about)
		}
	}
}

func TestAboutSaysLANToAdminsWhenOn(t *testing.T) {
	t.Parallel()
	g := newLANRig(t, nil)
	req := func(ip string) string {
		r, _ := http.NewRequest("GET", fleetapi.PathAbout, nil)
		r.RemoteAddr, r.Host = net.JoinHostPort(ip, "40001"), "100.64.0.1:7878"
		rec := httptest.NewRecorder()
		g.tn.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if !strings.Contains(req(opIP), `"lan":1`) || strings.Contains(req(ramIP), `"lan"`) {
		t.Errorf("admin %s, guest %s", req(opIP), req(ramIP))
	}
}

// Tailscale stopped, logged out or with no peers says nothing of a device:
// the last proof counts and no key is dropped. Only a running Tailscale that
// lists peers and not the device says it is gone.
func TestTailscaleStoppedIsNoWordOfTheDevice(t *testing.T) {
	t.Parallel()
	for _, st := range []*tailnet.Status{
		{Running: false, Self: tailnet.Peer{ID: "nHOST"}},
		{Running: false, Self: tailnet.Peer{ID: "nHOST"}, Peers: []tailnet.Peer{{ID: "nOTHER", Login: "op@example.com"}}},
		{Running: true, Self: tailnet.Peer{ID: "nHOST"}},
	} {
		ask := TailscaleAsk(func(context.Context) (*tailnet.Status, error) { return st, nil })
		if _, _, err := ask(context.Background(), "nOP"); err == nil || errors.Is(err, lan.ErrNoDevice) {
			t.Errorf("running %v, %d peers: %v", st.Running, len(st.Peers), err)
		}
	}
	running := &tailnet.Status{Running: true, Self: tailnet.Peer{ID: "nHOST"}, Peers: []tailnet.Peer{{ID: "nOTHER", Login: "op@example.com"}}}
	ask := TailscaleAsk(func(context.Context) (*tailnet.Status, error) { return running, nil })
	if _, _, err := ask(context.Background(), "nOP"); !errors.Is(err, lan.ErrNoDevice) {
		t.Errorf("running, the device not listed: %v", err)
	}
}

// GET /v1/files/lan hands out a bearer token: closed over the local network.
func TestNoTokenIsHandedOutOverTheLocalNetwork(t *testing.T) {
	t.Parallel()
	g := newLANRig(t, nil)
	k, b64 := deviceKey(t)
	if code := g.give(opIP, b64); code != 200 {
		t.Fatal(code)
	}
	before := g.hits.Load()
	if code, _, err := g.do(g.client(k, g.ln.keyID), "GET", fleetapi.PathFilesLAN, ""); err != nil || code != 404 || g.hits.Load() != before {
		t.Errorf("GET %s over the local network: %d %v, reached the API %v", fleetapi.PathFilesLAN, code, err, g.hits.Load() != before)
	}
}
