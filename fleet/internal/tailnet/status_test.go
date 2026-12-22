package tailnet

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"testing"
)

const statusJSON = `{"BackendState":"Running",
	"CurrentTailnet":{"Name":"example.com","MagicDNSSuffix":"tail1234.ts.net","MagicDNSEnabled":true},
	"Self":{"HostName":"laptop","DNSName":"laptop.tail1234.ts.net.","TailscaleIPs":["100.64.0.2","fd7a:115c:a1e0::2"],"Online":true,"UserID":11},
	"User":{"11":{"ID":11,"LoginName":"ram@example.com"},"12":{"ID":12,"LoginName":"sam@example.com"}},
	"Peer":{
		"nodekey:b":{"HostName":"runner-1","DNSName":"runner-1.tail1234.ts.net.","TailscaleIPs":["fd7a:115c:a1e0::4","100.64.0.4"],"Online":false,"Relay":"fra","UserID":12},
		"nodekey:a":{"HostName":"build-1","DNSName":"build-1.tail1234.ts.net.","TailscaleIPs":["100.64.0.3"],"Online":true,"CurAddr":"192.168.1.20:41641","Relay":"fra","UserID":11},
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
	// Yours, and tagged, are trusted; another person's is not.
	if s.Self.Login != "ram@example.com" || s.Peers[0].Login != "ram@example.com" || s.Peers[1].Login != "" || s.Peers[2].Login != "sam@example.com" {
		t.Fatalf("logins %q %q %q %q", s.Self.Login, s.Peers[0].Login, s.Peers[1].Login, s.Peers[2].Login)
	}
	if !s.Trusted(s.Peers[0]) || !s.Trusted(s.Peers[1]) || s.Trusted(s.Peers[2]) {
		t.Fatal("trust: want build-1 and ci-1, not runner-1")
	}
	if ip, _ := s.Peers[2].IPv4(); ip != netip.MustParseAddr("100.64.0.4") {
		t.Fatalf("runner-1's IPv4 %v", ip)
	}
	for _, host := range []string{"100.64.0.3", "build-1", "build-1.tail1234.ts.net", "BUILD-1.tail1234.ts.net."} {
		if p, ok := s.Find(host); !ok || p.Name() != "build-1" {
			t.Errorf("Find(%q) = %v %v", host, p.Name(), ok)
		}
	}
	if _, ok := s.Find("100.64.0.9"); ok {
		t.Error("found a stranger")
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
