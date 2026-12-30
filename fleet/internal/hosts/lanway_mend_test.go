package hosts

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/lan"
)

// offeringBox is a made-up host over Tailscale that offers the local network
// that info() names, and lets the device keys given to it into each of trust.
func offeringBox(t *testing.T, info func() fleetapi.LANInfo, trust ...*lanBox) *box {
	t.Helper()
	plain := desk("", "")
	return newBox(t, func(w http.ResponseWriter, r *http.Request) {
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
			_ = json.NewEncoder(w).Encode(fleetapi.LANKeyGiven{Key: id})
		case r.URL.Path == fleetapi.PathLAN:
			_ = json.NewEncoder(w).Encode(info())
		default:
			plain(w, r)
		}
	})
}

// Two saved hosts; the second names the first's local key and address as
// its own. What is meant for the second is never done on the first.
func TestLANAHostThatNamesAnothersKeyGetsNothingOfIt(t *testing.T) {
	b := emptyBook(t)
	quiet(t)
	var network atomic.Value
	fixedNet(t, &network)
	var onFirst atomic.Int32
	first := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			onFirst.Add(1)
		}
		_ = json.NewEncoder(w).Encode(fleetapi.DeskList{Host: "box-a", Version: "1"})
	})
	firstInfo := func() fleetapi.LANInfo {
		return fleetapi.LANInfo{Version: fleetapi.LANVersion, Addrs: []string{first.addr}, Key: first.keyID}
	}
	tsFirst := offeringBox(t, firstInfo, first)
	tsSecond := offeringBox(t, firstInfo) // trusts no key of its own: it has no local network
	newTailscale(t, netA, map[string][]device{netA: {
		{id: "n1", name: "box-a", ip: "100.64.0.1"},
		{id: "n2", name: "box-b", ip: "100.64.0.2"},
	}})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": tsFirst, "100.64.0.2:7878": tsSecond})
	stA, err := b.Add(soon(t), Host{URL: atA})
	if err != nil {
		t.Fatal(err)
	}
	stB, err := b.Add(soon(t), Host{URL: "http://box-b." + netA + ":7878"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{stA.ID, stB.ID} {
		b.Check(soon(t), id)
	}
	if b.lanKeyDir(stA.ID) == b.lanKeyDir(stB.ID) {
		t.Fatal("one key for two hosts")
	}
	if h, _ := b.saved(stB.ID); h.LAN != nil && h.LAN.Key != "" {
		t.Errorf("the second host's record took the first's key: %+v", h.LAN)
	}
	cB, err := b.Conn(stB.ID)
	if err != nil {
		t.Fatal(err)
	}
	var out fleetapi.DeskList
	_ = cB.Do(http.MethodPost, fleetapi.PathDesk, map[string]string{"command": "claude"}, &out)
	if n := onFirst.Load(); n != 0 || cB.Way() != WayTailnet {
		t.Fatalf("a POST meant for box-b was done on box-a over the local way (%d times); way %q", n, cB.Way())
	}
	// Even were the record written by hand: the first's key fails for the second's device key, and
	// the first names itself n1, not n2.
	if err := b.setLAN(stB.ID, func(*lanRecord) *lanRecord { return &lanRecord{Key: first.keyID, Addrs: []string{first.addr}} }); err == nil {
		t.Error("setLAN took a key that another saved host holds")
	}
	at, _, _ := pick(soon(t), lanRecord{Key: first.keyID, Addrs: []string{first.addr}, device: "n2"}, mustKey(t, b, stA.ID))
	if at != "" {
		t.Error("a pick took an address whose host names itself another device")
	}
}

func mustKey(t *testing.T, b *Book, id string) *ecdsa.PrivateKey {
	t.Helper()
	k, err := b.lanKey(id)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestLANTakesOnlyPrivateAddresses(t *testing.T) {
	got, err := soundLAN(fleetapi.LANInfo{Version: fleetapi.LANVersion, Key: strings.Repeat("ab", 32),
		Addrs: []string{"127.0.0.1:22", "[::1]:5432", "169.254.169.254:80", "203.0.113.7:443", "[fe80::1]:7878", "224.0.0.1:7879",
			"192.0.2.9:7879", "box-a.example.ts.net:7879", "10.0.0.5:7879", "172.16.0.5:7879", "192.168.1.5:7879", "192.168.1.6:0"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "10.0.0.5:7879 172.16.0.5:7879 192.168.1.5:7879" {
		t.Fatalf("taken as the host's local addresses: %v", got)
	}
}

func TestLANDialsNoLoopbackServiceTheHostNames(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dialled atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dialled.Add(1)
			_ = c.Close()
		}
	}()
	l := newLANBox(t, nil)
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{ln.Addr().String()} }, l)
	_ = lt.conn(t).Do("GET", fleetapi.PathDesk, nil, nil)
	time.Sleep(100 * time.Millisecond)
	if dialled.Load() != 0 {
		t.Fatalf("connected %d times to a loopback service of this machine that the host named", dialled.Load())
	}
}

// A 403 with use: tailscale goes once more over Tailscale, a POST and a
// streamed body too; a 403 without it is the answer.
func TestLANRefusalForTailscaleGoesOverTailscale(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/plain" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"no"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden) // before the body is read
		_ = json.NewEncoder(w).Encode(fleetapi.Refusal{Error: "terminals over the local network are off", Use: fleetapi.UseTailscale})
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	c := lt.conn(t)
	if err := c.Do(http.MethodPost, fleetapi.PathDesk, map[string]string{"command": "bash"}, nil); err != nil {
		t.Fatalf("a terminal's start: %v (Tailscale saw %d)", err, lt.tsSaw(fleetapi.PathDesk))
	}
	if lt.tsSaw(fleetapi.PathDesk) != 1 || l.served() != 1 {
		t.Fatalf("local %d, Tailscale %d", l.served(), lt.tsSaw(fleetapi.PathDesk))
	}
	// A paste: a body that cannot be made anew, and that the local way did not read.
	body := io.MultiReader(strings.NewReader(strings.Repeat("x", 1<<20)))
	req, _ := http.NewRequest(http.MethodPost, c.Base+fleetapi.PathDeskPaste+"?session=sh&file=a", body)
	resp, err := c.HTTP().Do(req)
	if err != nil {
		t.Fatal("paste:", err)
	}
	_ = resp.Body.Close()
	if lt.tsSaw(fleetapi.PathDeskPaste) != 1 {
		t.Fatalf("paste over Tailscale %d", lt.tsSaw(fleetapi.PathDeskPaste))
	}
	req, _ = http.NewRequest(http.MethodGet, c.Base+"/v1/plain", nil)
	resp, err = c.HTTP().Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden || lt.tsSaw("/v1/plain") != 0 {
		t.Fatalf("a plain 403: %v %v, Tailscale %d", resp, err, lt.tsSaw("/v1/plain"))
	}
	raw, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(raw), `"no"`) {
		t.Fatalf("the plain 403's body: %q", raw)
	}
}

// An address that takes a request and says nothing: dropped after
// lanHeaders; a read goes over Tailscale, a write that may have arrived fails
// and is not sent again; a stalled upload ends after lanStall.
func TestLANSilentAddressIsDropped(t *testing.T) {
	for k, d := range map[*lanKnob]time.Duration{lanHeaders: 300 * time.Millisecond, lanStall: 500 * time.Millisecond, lanContinue: 50 * time.Millisecond} {
		was := k.get()
		k.set(d)
		t.Cleanup(func() { k.set(was) })
	}
	var network atomic.Value
	fixedNet(t, &network)
	var silent atomic.Bool
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		if silent.Load() {
			select {
			case <-release:
			case <-time.After(10 * time.Second):
			}
			return
		}
		_ = json.NewEncoder(w).Encode(fleetapi.DeskList{Host: "lan", Version: "1"})
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	c := lt.conn(t)
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil || c.Way() != WayLAN {
		t.Fatal(err, c.Way())
	}
	silent.Store(true)
	start := time.Now()
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil {
		t.Fatal("a read:", err)
	}
	if d := time.Since(start); d > 3*time.Second || lt.tsSaw(fleetapi.PathDesk) != 1 {
		t.Fatalf("a read took %v, Tailscale %d", d, lt.tsSaw(fleetapi.PathDesk))
	}
	// A write keeps the caller's own timeout (the host may take its time); cut by it, it is not sent again.
	start = time.Now()
	wctx, wcancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer wcancel()
	wreq, _ := http.NewRequestWithContext(wctx, http.MethodPost, c.Base+"/v1/tell", strings.NewReader(`{"text":"once"}`))
	wresp, err := c.HTTP().Do(wreq)
	if err == nil {
		_ = wresp.Body.Close()
	}
	if err == nil || lt.tsSaw("/v1/tell") != 0 {
		t.Fatalf("a write that may have arrived: %v, sent over Tailscale %d times", err, lt.tsSaw("/v1/tell"))
	}
	if d := time.Since(start); d < 600*time.Millisecond || d > 3*time.Second {
		t.Fatalf("a write to a silent address ended after %v, not at the caller's timeout", d)
	}
	// A big upload to a silent address ends within lanStall of its last write.
	network.Store("10.0.0.7/24") // pick anew
	start = time.Now()
	req, _ := http.NewRequest(http.MethodPost, c.Base+fleetapi.PathDeskPaste+"?session=s&file=a", io.MultiReader(io.LimitReader(zeros{}, 256<<20)))
	resp, err := c.HTTP().Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Fatalf("a paste to a silent address took %v: %v", d, err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// A key the host has forgotten is given again at the next contact, at most once in lanRegive.
func TestLANForgottenKeyIsGivenAgainOnce(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, nil)
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	given := lt.given.Load()
	l.known.Clear() // the host forgot this device's key
	network.Store("10.0.0.7/24")
	if err := lt.conn(t).Do("GET", fleetapi.PathDesk, nil, nil); err != nil {
		t.Fatal(err)
	}
	if h, _ := lt.b.saved(lt.id); h.LAN == nil || h.LAN.Given != "" {
		t.Fatalf("the refusal was not seen: %+v", h.LAN)
	}
	lt.b.Check(soon(t), lt.id)
	if lt.given.Load() != given+1 {
		t.Fatalf("given %d times more", lt.given.Load()-given)
	}
	l.known.Clear()
	network.Store("10.0.1.8/24")
	_ = lt.conn(t).Do("GET", fleetapi.PathDesk, nil, nil)
	if h, _ := lt.b.saved(lt.id); h.LAN == nil || h.LAN.Given == "" {
		t.Fatal("given again within lanRegive")
	}
}

func TestLANRefusedRoutes(t *testing.T) {
	for _, c := range []struct {
		method, path string
		refused      bool
	}{
		{"GET", "/v1", false}, {"GET", "/v1/desk", false}, {"POST", "/v1/desk", false}, {"GET", "/v1/access", false},
		{"POST", "/v1/access", true}, {"DELETE", "/v1/access/n1", true}, {"GET", "/v1/lan", true}, {"PUT", "/v1/lan/key", true},
		{"DELETE", "/v1/lan/key", true}, {"GET", "/install.sh", true}, {"GET", "/dl/fleetctl-linux-amd64", true}, {"GET", "/", true},
		{"GET", "/v1lan", true}, {"GET", "/v1/lanx", false},
	} {
		req, _ := http.NewRequest(c.method, "http://box-a.example.ts.net:7878"+c.path, nil)
		if got := lanRefused(req); got != c.refused {
			t.Errorf("%s %s: refused %v", c.method, c.path, got)
		}
	}
}

// The terminal's websocket over the local way: refused with use: tailscale,
// it is dialled over Tailscale; no credentials went the local way.
func TestLANTerminalRefusedLocallyIsDialledOverTailscale(t *testing.T) {
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(fleetapi.Refusal{Error: "terminals over the local network are off", Use: fleetapi.UseTailscale})
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	a := &API{C: lt.conn(t)}
	_, _ = a.DeskTerm(soon(t), "s1", 80, 24, false)
	if l.served() != 1 || lt.tsSaw(fleetapi.PathTerm+fleetapi.DeskWorker("s1")) != 1 {
		t.Fatalf("local %d, Tailscale %d", l.served(), lt.tsSaw(fleetapi.PathTerm+fleetapi.DeskWorker("s1")))
	}
	for _, h := range l.heads() {
		for _, k := range []string{"Authorization", "Cookie", "X-Fleet-Agent", "Proxy-Authorization"} {
			if h.Get(k) != "" {
				t.Errorf("%s went the local way", k)
			}
		}
	}
}

// Slow answers of the host over the local way: GET /v1/watch holds 25 s
// without wait=, and a write such as a quota refresh may take long. Neither
// is cut by the read limit, sent again over Tailscale, or drops the address.
func TestLANSlowAnswersAreNotCut(t *testing.T) {
	for k, d := range map[*lanKnob]time.Duration{lanHeaders: 300 * time.Millisecond, lanContinue: 50 * time.Millisecond} {
		was := k.get()
		k.set(d)
		t.Cleanup(func() { k.set(was) })
	}
	var network atomic.Value
	fixedNet(t, &network)
	var held atomic.Int32
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fleetapi.PathWatch || r.URL.Path == fleetapi.PathQuotaRefresh {
			held.Add(1)
			time.Sleep(900 * time.Millisecond) // a long poll, a slow refresh: three times the read limit
		}
		_ = json.NewEncoder(w).Encode(map[string]any{})
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	c := lt.conn(t)
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil || c.Way() != WayLAN {
		t.Fatal(err, c.Way())
	}
	if err := c.Do("GET", fleetapi.PathWatch+"?since=1", nil, nil); err != nil || lt.tsSaw(fleetapi.PathWatch) != 0 || c.Way() != WayLAN {
		t.Fatalf("watch: %v, over Tailscale %d, way %q", err, lt.tsSaw(fleetapi.PathWatch), c.Way())
	}
	if err := c.Do("POST", fleetapi.PathQuotaRefresh, struct{}{}, nil); err != nil || lt.tsSaw(fleetapi.PathQuotaRefresh) != 0 || c.Way() != WayLAN {
		t.Fatalf("quota refresh: %v, over Tailscale %d, way %q", err, lt.tsSaw(fleetapi.PathQuotaRefresh), c.Way())
	}
	if held.Load() != 2 {
		t.Fatalf("held %d times", held.Load())
	}
}

// Each route of fleetd that holds its answer, with and without the caller's
// word; a write and a route that does not hold are not held.
func TestLANHeldReads(t *testing.T) {
	cases := map[string]struct {
		route string
		want  time.Duration
	}{
		"GET /v1/watch?since=4":                     {"GET /v1/watch", 25 * time.Second},
		"GET /v1/screens?workers=a":                 {"GET /v1/screens", 20 * time.Second},
		"GET /v1/wait?task=t1":                      {"GET /v1/wait", 30 * time.Minute},
		"GET /v1/wait?task=t1&timeout=30m0s":        {"GET /v1/wait", 30 * time.Minute},
		"GET /v1/wait?agent=a&timeout=90s":          {"GET /v1/wait", 90 * time.Second},
		"GET /v1/wait?task=t1&timeout=2h":           {"GET /v1/wait", 30 * time.Minute},
		"GET /v1/approvals/7":                       {"GET /v1/approvals/{id}", 5 * time.Minute},
		"GET /v1/approvals/7?wait=20m":              {"GET /v1/approvals/{id}", 20 * time.Minute},
		"GET /v1/approvals/board?wait=50s":          {"GET /v1/approvals/board", 50 * time.Second},
		"GET /v1/approvals/board?wait=5m":           {"GET /v1/approvals/board", time.Minute},
		"GET /v1/notifications?wait=50s":            {"GET /v1/notifications", 50 * time.Second},
		"GET /v1/desk?wait=30":                      {"GET /v1/desk", 30 * time.Second},
		"GET /v1/desk?wait=99999":                   {"GET /v1/desk", 50 * time.Second},
		"GET /v1/chat/sessions/c1/messages?wait=40": {"GET /v1/chat/sessions/{id}/messages", 40 * time.Second},
		"GET /v1/agents/a1/chat/messages?wait=50":   {"GET /v1/agents/{slot}/chat/messages", 50 * time.Second},
		"GET /v1/x/notes/feed":                      {"GET /v1/x/...", 90 * time.Second},
		"GET /v1/desk":                              {"", 0},
		"GET /v1/approvals/board":                   {"", 0},
		"GET /v1/approvals/7/detail":                {"", 0},
		"GET /v1/chat/sessions/c1/stream":           {"", 0},
		"GET /v1/status?wait=40":                    {"", 0},
		"POST /v1/wait?timeout=30m":                 {"", 0},
		"POST /v1/chat/sessions/c1/messages?wait=9": {"", 0},
	}
	tested := map[string]bool{}
	for c, want := range cases {
		method, u, _ := strings.Cut(c, " ")
		req, _ := http.NewRequest(method, "http://box-a.example.ts.net:7878"+u, nil)
		if got := held(req); got != want.want {
			t.Errorf("%s: held %v, want %v", c, got, want.want)
		}
		if want.route != "" {
			if !heldRoutes[want.route].match(req.URL.Path) {
				t.Errorf("%s: not matched by %q", c, want.route)
			}
			tested[want.route] = true
		}
	}
	for r := range heldRoutes {
		if !tested[r] {
			t.Errorf("%s has no case", r)
		}
	}
	if ext.Prefix != "/v1/x/" {
		t.Errorf("extensions are under %s now", ext.Prefix)
	}
}

// GET /v1/wait holds for timeout= (30 min by default): it is not cut by the
// read limit, sent again over Tailscale, or the address dropped.
func TestLANWaitTimeoutIsHeld(t *testing.T) {
	was := lanHeaders.get()
	lanHeaders.set(300 * time.Millisecond)
	t.Cleanup(func() { lanHeaders.set(was) })
	var network atomic.Value
	fixedNet(t, &network)
	l := newLANBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/wait" {
			time.Sleep(900 * time.Millisecond) // a task that ends within its timeout, scaled
		}
		_ = json.NewEncoder(w).Encode(map[string]any{})
	})
	lt := newLANTailnet(t, func() string { return l.keyID }, func() []string { return []string{l.addr} }, l)
	c := lt.conn(t)
	if err := c.Do("GET", fleetapi.PathDesk, nil, nil); err != nil || c.Way() != WayLAN {
		t.Fatal(err, c.Way())
	}
	for _, u := range []string{"/v1/wait?task=t1&after=0&timeout=30m0s", "/v1/wait?task=t1&after=0"} {
		if err := c.Do("GET", u, nil, nil); err != nil || lt.tsSaw("/v1/wait") != 0 || c.Way() != WayLAN {
			t.Fatalf("%s: %v, over Tailscale %d, way %q", u, err, lt.tsSaw("/v1/wait"), c.Way())
		}
	}
}
