package hosts

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A token goes only to an address that was checked for this very connection.

// resolverSays makes every name an address of the test's choosing.
func resolverSays(t *testing.T, ip [4]byte) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		b := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			i := 12
			for i < n && b[i] != 0 {
				i += int(b[i]) + 1
			}
			if i+5 > n {
				continue
			}
			r := append([]byte{}, b[:i+5]...)
			copy(r[2:12], []byte{0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0})
			if b[i+2] == 1 { // an A question
				r[7] = 1
				r = append(append(r, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 5, 0, 4), ip[:]...)
			}
			_, _ = pc.WriteTo(r, from)
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	oldProxy := proxyFromEnv
	proxyFromEnv = func(*http.Request) (*url.URL, error) { return nil, nil }
	t.Cleanup(func() { net.DefaultResolver, proxyFromEnv = old, oldProxy; pc.Close() })
}

// twoMachines are two boxes on one port: the one that a false DNS answer
// names, at 127.0.0.1, and the device itself, at 127.0.0.2.
func twoMachines(t *testing.T, hosts *atomic.Value) (wrong, right *box, port string) {
	t.Helper()
	wrong = newBox(t, nil)
	_, port, _ = net.SplitHostPort(addr(wrong))
	ln, err := net.Listen("tcp", "127.0.0.2:"+port)
	if err != nil {
		t.Skipf("no second loopback address here: %v", err)
	}
	right = &box{}
	right.Server = &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		right.mu.Lock()
		right.heads = append(right.heads, r.Header.Clone())
		right.mu.Unlock()
		hosts.Store(r.Host)
		_, _ = w.Write([]byte(`{}`))
	})}}
	right.Start()
	t.Cleanup(right.Close)
	return wrong, right, port
}

func TestAFalseDNSAnswerGetsNoToken(t *testing.T) {
	var host atomic.Value
	wrong, right, port := twoMachines(t, &host)
	resolverSays(t, [4]byte{127, 0, 0, 1})
	b := emptyBook(t)
	name := "box-a." + netA + ":" + port
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "127.0.0.2"}}})
	if err := SaveFleet(Fleet{Tailnet: netA, URL: "http://" + name, Host: "box-a", Device: "n1", Trusted: true}); err != nil {
		t.Fatal(err)
	}
	// Every way a request leaves, over the connections that commands share.
	eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
		n := right.requests()
		_ = call(context.Background(), &Conn{Base: "http://" + name, Tailnet: netA, Token: tokA, Reached: time.Now()})
		if right.requests() == n || !right.saw(tokA) || host.Load() != name {
			t.Errorf("the device got %d requests, for %v", right.requests()-n, host.Load())
		}
		if wrong.requests() != 0 {
			t.Fatalf("the address that DNS gave got %d requests, with %q", wrong.requests(), wrong.tokens())
		}
	})
	// And over a saved host's own.
	c, err := b.Conn(b.List()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	o := *c
	o.Token = tokA
	if err := o.Do("GET", "/v1/x", nil, nil); err != nil || wrong.requests() != 0 {
		t.Fatalf("%v; the address that DNS gave got %d requests", err, wrong.requests())
	}
}

func TestANameTailscaleDoesNotKnowGetsNoToken(t *testing.T) {
	a := newBox(t, nil)
	resolverSays(t, [4]byte{127, 0, 0, 1})
	b := emptyBook(t)
	u := "http://box-x.example.com:" + a.URL[strings.LastIndex(a.URL, ":")+1:]
	newTailscale(t, netA, map[string][]device{netA: nil})
	if err := SaveFleet(Fleet{Tailnet: netA, URL: u, Host: "box-x"}); err != nil {
		t.Fatal(err)
	}
	own, err := b.Conn(b.List()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Conn{{Base: u, Tailnet: netA, Reached: time.Now()}, own} {
		o := *c
		o.Token = tokA
		if err := o.Do("GET", "/v1/x", nil, nil); err == nil || !strings.Contains(err.Error(), "hosts add") || a.requests() != 0 {
			t.Fatalf("%v, %d requests", err, a.requests())
		}
	}
	// One that is not saved at all.
	c := &Conn{Base: "http://box-y.example.com:7878", Tailnet: netA, Token: tokA}
	if err := c.Do("GET", "/v1/x", nil, nil); err == nil || !strings.Contains(err.Error(), "not saved") {
		t.Fatal(err)
	}
}

// With https the name stays the connection's, and the address is the checked one.
func TestHTTPSIsDialledToTheCheckedAddress(t *testing.T) {
	resolverSays(t, [4]byte{127, 0, 0, 1})
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("no second loopback address here: %v", err)
	}
	var sni, got atomic.Value
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		sni.Store(r.TLS.ServerName)
		got.Store(r.Header.Get("Authorization"))
	})}}
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	base, _ := url.Parse("https://box-a." + netA + ":" + port)
	next := &http.Transport{Proxy: proxyFor, DialContext: dialTo(&net.Dialer{Timeout: 5 * time.Second}), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	defer next.CloseIdleConnections()
	resp, err := (&http.Client{Transport: &carrier{base: base, token: tokA, next: next,
		here: func(context.Context, bool) (place, error) { return place{Addr: netip.MustParseAddr("127.0.0.2")}, nil }}}).Get(base.String() + "/v1/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if sni.Load() != "box-a."+netA || got.Load() != "Bearer "+tokA {
		t.Fatalf("%v, %v", sni.Load(), got.Load())
	}
}

func TestNoAddressNoToken(t *testing.T) {
	a := newBox(t, nil)
	c := &Conn{Base: a.URL, Token: tokA, here: func(context.Context, bool) (place, error) { return place{Addr: netip.Addr{}}, nil }}
	if err := c.Do("GET", "/v1/x", nil, nil); err == nil || a.requests() != 0 {
		t.Fatalf("%v, %d requests", err, a.requests())
	}
}

// boxA is a saved host box-a, whose device is n1, and wherever that name leads later.
func boxA(t *testing.T) (*Book, *fakeTailscale, *box, string) {
	t.Helper()
	b := emptyBook(t)
	quiet(t)
	a := newBox(t, desk("", ""))
	ts := newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a, "100.64.0.2:7878": a})
	st, err := b.Add(soon(t), Host{URL: atA})
	if err != nil {
		t.Fatal(err)
	}
	return b, ts, a, st.ID
}

// both ways to a saved host: the older commands' and the book's.
func ways(t *testing.T, b *Book, id string) []*Conn {
	c, err := b.Conn(id)
	if err != nil {
		t.Fatal(err)
	}
	return []*Conn{{Base: atA, Tailnet: netA, Reached: time.Now()}, c}
}

func sendAsOperator(t *testing.T, c *Conn) error {
	t.Helper()
	op, err := c.AsOperator()
	if err != nil {
		t.Fatal(err)
	}
	if op.Token == "" {
		t.Fatal("there is no token to send: the test proves nothing")
	}
	return op.Do("GET", "/v1/x", nil, nil)
}

func TestTheEnvironmentsTokenDoesNotFollowAName(t *testing.T) {
	b, ts, a, id := boxA(t)
	t.Setenv(OperatorTokenEnv, tokA)
	t.Setenv(OperatorTokenTailnetEnv, netA)
	ts.set(netA, device{id: "n2", name: "box-a", ip: "100.64.0.2"})
	time.Sleep(2 * seenFor)
	for i, c := range ways(t, b, id) {
		if err := sendAsOperator(t, c); err == nil || !strings.Contains(err.Error(), "hosts add "+atA) || a.saw(tokA) {
			t.Fatalf("way %d: %v; it got the token: %v", i, err, a.saw(tokA))
		}
	}
	if st := b.Check(soon(t), id); st.State != StateDenied || !strings.Contains(st.Why, "hosts add "+atA) {
		t.Fatalf("%+v", st)
	}
	// The person says that it is theirs.
	if _, err := b.Add(soon(t), Host{URL: atA}); err != nil {
		t.Fatal(err)
	}
	for i, c := range ways(t, b, id) {
		if err := sendAsOperator(t, c); err != nil || !a.saw(tokA) {
			t.Fatalf("way %d: %v", i, err)
		}
	}
}

// Without a token the new device is taken; that is no person's word for a token later.
func TestADeviceTakenByItselfGetsNoTokenLater(t *testing.T) {
	b, ts, a, id := boxA(t)
	ts.set(netA, device{id: "n2", name: "box-a", ip: "100.64.0.2"})
	time.Sleep(2 * seenFor)
	if st := b.Check(soon(t), id); st.State != StateUp {
		t.Fatalf("%+v", st)
	}
	t.Setenv(OperatorTokenEnv, tokA)
	t.Setenv(OperatorTokenTailnetEnv, netA)
	for i, c := range ways(t, b, id) {
		if err := sendAsOperator(t, c); err == nil || a.saw(tokA) {
			t.Fatalf("way %d: %v; it got the token: %v", i, err, a.saw(tokA))
		}
	}
}

// What a search of the tailnet saves by itself is no person's word either.
func TestASearchDoesNotConfirmADevice(t *testing.T) {
	b, ts, a, id := boxA(t)
	p, err := b.StateFile(id, TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	put(t, p, tokA)
	ts.set(netA, device{id: "n2", name: "box-a", ip: "100.64.0.2"})
	time.Sleep(2 * seenFor)
	if err := SaveFleet(Fleet{Tailnet: netA, URL: atA, Host: "box-a", Device: "n2", Trusted: true}); err != nil {
		t.Fatal(err)
	}
	for i, c := range ways(t, b, id) {
		if err := sendAsOperator(t, c); err == nil || a.saw(tokA) {
			t.Fatalf("way %d: %v; it got the token: %v", i, err, a.saw(tokA))
		}
	}
}

// An older fleetctl beside this one goes on to another host of the tailnet:
// the folder it keeps for the tailnet is nobody's here from then on.
func TestAnOlderFleetctlGoesOnToAnotherHost(t *testing.T) {
	dir := oldFiles(t)
	b := open(t)
	a := b.List()[0]
	const other = "http://192.0.2.77:7878"
	put(t, filepath.Join(dir, "fleets.json"), `{"fleets":[{"tailnet":"`+netA+`","url":"`+other+`","host":"box-c"},{"tailnet":"`+netB+`","url":"`+urlB+`","host":"box-b"}]}`)
	put(t, filepath.Join(dir, "fleets", netA, TokenFile), "op-c")
	l := b.List()
	if len(l) != 3 || l[2].URL != other {
		t.Fatalf("%+v", l)
	}
	for _, h := range []Host{a, l[2]} {
		if tok := tokenOf(t, b, h.ID); tok != "" {
			t.Errorf("%s has the token %q", h.Name, tok)
		}
		if err := b.Remove(h.ID); err != nil {
			t.Fatal(err)
		}
	}
	files := tree(t, dir)
	if files["fleets/"+netA+"/"+TokenFile] != "op-c" || files["fleets/"+netA+"/"+DeskUIFile] == "" {
		t.Fatalf("the folder's files are gone: %v", files)
	}
	// A host saved here later does not get the folder either.
	if err := SaveFleet(Fleet{Tailnet: netA, URL: "http://192.0.2.78:7878", Host: "box-d"}); err != nil {
		t.Fatal(err)
	}
	if f, _ := FleetOn(netA); tokenOf(t, b, f.ID) != "" {
		t.Fatal("a new host has a token of the folder")
	}
}

// A host that moved to another address is still the one the older fleetctl means.
func TestAMovedHostKeepsItsFolder(t *testing.T) {
	oldFiles(t)
	b := open(t)
	a := b.List()[0]
	for _, u := range []string{urlA, "http://192.0.2.12:7878"} {
		if err := SaveFleet(Fleet{Tailnet: netA, URL: u, Host: "box-a", Device: "n1", Trusted: true}); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.List()) != 2 || tokenOf(t, b, a.ID) != "op-a" {
		t.Fatalf("%+v", b.List())
	}
}

func TestAFleetsFileThatCannotBeReadDecidesNothing(t *testing.T) {
	dir := oldFiles(t)
	quiet(t)
	b := open(t)
	a := b.List()[0]
	put(t, filepath.Join(dir, "fleets.json"), "{")
	f, err := b.read()
	if err != nil {
		t.Fatal(err)
	}
	if tok, err := b.token(f.byID(a.ID)); err != nil || tok != "" {
		t.Errorf("%q, %v", tok, err)
	}
	if err := b.Remove(a.ID); err == nil || !strings.Contains(err.Error(), "fleets.json") {
		t.Error(err)
	}
	if len(b.List()) != 2 || !exists(filepath.Join(dir, "fleets", netA, TokenFile)) {
		t.Fatal("something was removed")
	}
}

func TestAHostTheOlderFleetctlSavesAgainShows(t *testing.T) {
	dir := oldFiles(t)
	b := open(t)
	raw, _ := os.ReadFile(filepath.Join(dir, "fleets.json"))
	if err := b.Remove(b.List()[0].ID); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "fleets.json"), string(raw))
	if l := b.List(); len(l) != 2 || l[1].Tailnet != netA {
		t.Fatalf("%+v", l)
	}
}

func TestATimeFromAWrongClock(t *testing.T) {
	now := time.Now()
	ahead := now.Add(300 * 24 * time.Hour)
	if s := seenAt(ahead, now); s != ahead.Local().Format("2 Jan 2006 15:04") {
		t.Errorf("shown as %q", s)
	}
	oldFiles(t)
	b := open(t)
	id := b.List()[0].ID
	if err := b.edit(func(f *bookFile) error { f.byID(id).Seen = ahead; return nil }); err != nil {
		t.Fatal(err)
	}
	b.touch(id, now)
	if got := b.List()[0].Seen; !got.Equal(now) {
		t.Errorf("it stays at %s", got)
	}
}

// A host that never gives its list is asked ever less often. The pauses are
// a lower limit, so a slow machine cannot fail this.
func TestTheBackOffGrows(t *testing.T) {
	fast(t)
	pauseFirst, pauseMost = 5*time.Millisecond, time.Minute
	b := emptyBook(t)
	const rounds = 7
	asked := make(chan time.Time, 1000)
	var bad atomic.Bool
	good := desk("", "")
	x := newBox(t, func(w http.ResponseWriter, r *http.Request) {
		if bad.Load() {
			if r.URL.Path == "/v1/whoami" {
				asked <- time.Now()
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		good(w, r)
	})
	addLocal(t, b, "x", x.URL, tokA)
	bad.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	m := b.Watch(ctx)
	defer func() { cancel(); m.wg.Wait() }()
	var first, last time.Time
	for i := range rounds {
		select {
		case last = <-asked:
		case <-soon(t).Done():
			t.Fatalf("asked %d times", i)
		}
		if i == 0 {
			first = last
		}
	}
	if took, least := last.Sub(first), 5*(1<<(rounds-1)-1)*time.Millisecond; took < least*9/10 {
		t.Fatalf("%d rounds in %s, not %s", rounds, took, least)
	}
}

func TestADeviceWithoutAnIDGetsNoToken(t *testing.T) {
	b := emptyBook(t)
	a := newBox(t, nil)
	newTailscale(t, netA, map[string][]device{netA: {{name: "box-a", ip: "100.64.0.1"}}})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a})
	if err := SaveFleet(Fleet{Tailnet: netA, URL: atA, Host: "box-a"}); err != nil {
		t.Fatal(err)
	}
	c, err := b.Conn(b.List()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	o := *c
	o.Token = tokA
	if err := o.Do("GET", "/v1/x", nil, nil); err == nil || !strings.Contains(err.Error(), "which device") || a.requests() != 0 {
		t.Fatalf("%v, %d requests", err, a.requests())
	}
}
