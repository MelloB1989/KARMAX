package tailnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const statusJSON = `{"BackendState":"Running",
	"CurrentTailnet":{"Name":"example.com","MagicDNSSuffix":"tail1234.ts.net","MagicDNSEnabled":true},
	"Self":{"HostName":"laptop","DNSName":"laptop.tail1234.ts.net.","TailscaleIPs":["100.64.0.2","fd7a:115c:a1e0::2"],"Online":true,"UserID":11},
	"User":{"11":{"ID":11,"LoginName":"ram@example.com"},"12":{"ID":12,"LoginName":"sam@example.com"}},
	"Peer":{
		"nodekey:b":{"HostName":"runner-1","DNSName":"runner-1.tail1234.ts.net.","TailscaleIPs":["fd7a:115c:a1e0::4","100.64.0.4"],"Online":false,"Relay":"fra","UserID":12},
		"nodekey:a":{"ID":"nTEST1CNTRL","HostName":"build-1","DNSName":"build-1.tail1234.ts.net.","TailscaleIPs":["100.64.0.3"],"Online":true,"CurAddr":"192.168.1.20:41641","Relay":"fra","UserID":11},
		"nodekey:c":{"HostName":"ci-1","DNSName":"ci-1.tail1234.ts.net.","TailscaleIPs":["100.64.0.5"],"Online":true,"UserID":12,"Tags":["tag:server"]}}}`

func TestStatusReadsTheTailnetAndItsPeers(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "tailscaled.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var query, auth string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/localapi/v0/status" {
			http.NotFound(w, r)
			return
		}
		query, auth = r.URL.RawQuery, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(statusJSON))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	s, err := (&Local{Socket: sock}).Status(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if query != "peers=false" || auth != "" {
		t.Fatalf("query %q auth %q", query, auth)
	}
	if !s.Running || s.Tailnet != "example.com" || s.Suffix != "tail1234.ts.net" || s.Self.Name() != "laptop" {
		t.Fatalf("status %+v", s)
	}
	if len(s.Peers) != 3 || s.Peers[0].Name() != "build-1" || s.Peers[1].Name() != "ci-1" || s.Peers[2].Name() != "runner-1" {
		t.Fatalf("peers %+v", s.Peers)
	}
	if s.Peers[0].ID != "nTEST1CNTRL" || s.Peers[1].ID != "" {
		t.Fatalf("device IDs %q %q", s.Peers[0].ID, s.Peers[1].ID)
	}
	// Yours, and tagged, are trusted; another person's is not.
	if s.Self.Login != "ram@example.com" || s.Peers[0].Login != "ram@example.com" || s.Peers[1].Login != "" || s.Peers[2].Login != "sam@example.com" {
		t.Fatalf("logins %q %q %q %q", s.Self.Login, s.Peers[0].Login, s.Peers[1].Login, s.Peers[2].Login)
	}
	if !s.Trusted(s.Peers[0]) || !s.Trusted(s.Peers[1]) || s.Trusted(s.Peers[2]) {
		t.Fatal("trust: want build-1 and ci-1, not runner-1")
	}
	s.Peers = append(s.Peers, Peer{ID: "nCAROL", DNSName: "carol.tail9999.ts.net", Login: "carol@example.org"})
	var people []string
	for _, w := range s.People() { // ci-1 is tagged, carol's is shared from another tailnet
		people = append(people, fmt.Sprint(w.Login, w.Shared))
	}
	if got := strings.Join(people, " "); got != "ram@example.comfalse ram@example.comfalse sam@example.comfalse carol@example.orgtrue" {
		t.Errorf("people: %s", got)
	}
	if ip, _ := s.Peers[2].IPv4(); ip != netip.MustParseAddr("100.64.0.4") {
		t.Fatalf("runner-1's IPv4 %v", ip)
	}
	for _, host := range []string{"100.64.0.3", "build-1", "build-1.", "build-1.tail1234.ts.net", "BUILD-1.tail1234.ts.net."} {
		if p, ok := s.Device(host); !ok || p.Name() != "build-1" {
			t.Errorf("Device(%q) = %v %v", host, p.Name(), ok)
		}
	}
	s.Self.HostName = "build-1"
	s.Peers = append(s.Peers, Peer{HostName: "build-1", DNSName: "build-1-1.tail1234.ts.net"}, Peer{HostName: "x", DNSName: "build-1.tail9.ts.net"})
	if p, ok := s.Device("build-1"); !ok || p.ID != "nTEST1CNTRL" || len(s.Alike("Build-1")) != 2 {
		t.Errorf("Device(build-1) = %+v %v, alike %+v", p, ok, s.Alike("Build-1"))
	}
	if p, ok := s.Device("LAPTOP"); !ok || p.DNSName != s.Self.DNSName {
		t.Errorf("Device(LAPTOP) = %+v %v", p, ok)
	}
	s.Peers = append(s.Peers, Peer{DNSName: "build-1.tail1234.ts.net"})
	for _, host := range []string{"100.64.0.9", "x", "", "build-1", "ci-1.example.com"} {
		if p, ok := s.Device(host); ok {
			t.Errorf("Device(%q) = %+v", host, p)
		}
	}
}

func TestPathSaysHowTrafficFlows(t *testing.T) {
	for _, c := range []struct {
		p    Peer
		want string
	}{
		{Peer{CurAddr: "192.168.1.20:41641", Relay: "fra"}, "direct, LAN"},
		{Peer{CurAddr: "10.0.0.7:41641"}, "direct, LAN"},
		{Peer{CurAddr: "[fe80::1]:41641"}, "direct, LAN"},
		{Peer{CurAddr: "192.0.2.10:41641", Relay: "fra"}, "direct"},
		{Peer{CurAddr: "[2001:db8::1]:41641"}, "direct"},
		{Peer{Relay: "fra"}, "relay fra"},
		{Peer{Relay: "fra", PeerRelay: "100.64.0.9:7777"}, "peer relay"},
		{Peer{}, ""},
	} {
		if got := c.p.Path(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}

// The macOS app's LocalAPI is a loopback port that wants its token.
func TestStatusOverTheAppPortSendsItsToken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pw, ok := r.BasicAuth(); !ok || pw != "s3cr3t" || r.Header.Get("Sec-Tailscale") != "localapi" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(statusJSON))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	s, err := (&Local{Addr: ln.Addr().String(), Token: "s3cr3t"}).Status(context.Background(), true)
	if err != nil || s.Tailnet != "example.com" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := (&Local{Addr: ln.Addr().String()}).Status(context.Background(), true); err == nil {
		t.Fatal("no token, and an answer")
	}
}

// appLocalAPI is the app's LocalAPI on a loopback port, answering only token.
func appLocalAPI(t *testing.T, token string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if _, pw, ok := r.BasicAuth(); !ok || pw != token || r.Host != "local-tailscaled.sock" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(statusJSON))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// resolver is the app's files as a test sets them; it counts its reads.
type resolver struct {
	mu          sync.Mutex
	addr, token string
	ok          bool
	n           int
}

func (r *resolver) set(addr, token string, ok bool) {
	r.mu.Lock()
	r.addr, r.token, r.ok = addr, token, ok
	r.mu.Unlock()
}

func (r *resolver) resolve() (string, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	return r.addr, r.token, r.ok
}

func (r *resolver) reads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

// The app restarted on another port: the closed one fails, and the new one is found.
func TestTheAppIsFoundAgainOnANewPort(t *testing.T) {
	var c1, c2 atomic.Int32
	old, cur := appLocalAPI(t, "tok-1", &c1), appLocalAPI(t, "tok-2", &c2)
	r := &resolver{}
	r.set(old.Listener.Addr().String(), "tok-1", true)
	l := &Local{Resolve: r.resolve}
	if s, err := l.Status(context.Background(), false); err != nil || s.Tailnet != "example.com" || r.reads() != 1 {
		t.Fatalf("first: %+v %v, %d reads", s, err, r.reads())
	}
	if _, err := l.Status(context.Background(), false); err != nil || r.reads() != 1 {
		t.Fatalf("again: %v, %d reads, want the first one kept", err, r.reads())
	}
	old.Close()
	r.set(cur.Listener.Addr().String(), "tok-2", true)
	if s, err := l.Status(context.Background(), false); err != nil || s.Tailnet != "example.com" {
		t.Fatalf("after the restart: %+v %v", s, err)
	}
	if r.reads() != 2 || c2.Load() != 1 || l.Where() != cur.Listener.Addr().String() {
		t.Fatalf("%d reads, %d calls to the new port, where %q", r.reads(), c2.Load(), l.Where())
	}
}

// A token the app no longer takes is a 401: the new one is read, and the request tried again.
func TestAStaleTokenIsReadAgain(t *testing.T) {
	var calls atomic.Int32
	srv := appLocalAPI(t, "fresh", &calls)
	r := &resolver{}
	r.set(srv.Listener.Addr().String(), "stale", true)
	l := &Local{Resolve: r.resolve}
	if _, err := l.Status(context.Background(), false); err == nil || strings.Contains(err.Error(), "stale") {
		t.Fatalf("a token that stays wrong: %v", err)
	}
	if r.reads() != 2 || calls.Load() != 1 {
		t.Fatalf("%d reads, %d calls: the same token is not tried twice", r.reads(), calls.Load())
	}
	r.set(srv.Listener.Addr().String(), "fresh", true)
	if s, err := l.Status(context.Background(), false); err != nil || s.Tailnet != "example.com" {
		t.Fatalf("%+v %v", s, err)
	}
	if r.reads() != 3 || calls.Load() != 3 {
		t.Fatalf("%d reads, %d calls", r.reads(), calls.Load())
	}
}

// No app yet is an error, and it is looked for again on the next request.
func TestNoAppYetIsLookedForAgain(t *testing.T) {
	var calls atomic.Int32
	srv := appLocalAPI(t, "tok", &calls)
	r := &resolver{}
	l := &Local{Resolve: r.resolve}
	if _, err := l.Status(context.Background(), false); !errors.Is(err, errNoApp) || l.Where() != "" {
		t.Fatalf("err %v, where %q", err, l.Where())
	}
	r.set(srv.Listener.Addr().String(), "tok", true)
	if s, err := l.Status(context.Background(), false); err != nil || s.Tailnet != "example.com" {
		t.Fatalf("%+v %v", s, err)
	}
}
