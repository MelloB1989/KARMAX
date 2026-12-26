package fleetd

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLocalAddr(t *testing.T) {
	have := func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}, &net.IPNet{IP: net.ParseIP("100.64.0.7"), Mask: net.CIDRMask(32, 32)}}, nil
	}
	for _, c := range []struct {
		addr    string
		want    bool
		wantErr bool
	}{
		{"100.64.0.7:7879", true, false},
		{"100.64.0.8:7879", false, false},
		{":7879", true, false},
		{"0.0.0.0:7879", true, false},
		{"[::]:7879", true, false},
		{"orchestrator.example:7879", true, false}, // a name: left to the bind
		{"100.64.0.7", false, true},
	} {
		got, err := localAddr(c.addr, have)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("localAddr(%q) = %v, %v; want %v (error %v)", c.addr, got, err, c.want, c.wantErr)
		}
	}
	if _, err := localAddr("100.64.0.7:1", func() ([]net.Addr, error) { return nil, errors.New("no interfaces") }); err == nil {
		t.Error("an interface error was not passed on")
	}
}

func TestWaitSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ws") // short: a unix socket's path is bounded
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	os.WriteFile(path, nil, 0o600) // a file is not the socket
	var mu sync.Mutex
	logged := 0
	done := make(chan struct{})
	go func() {
		waitSocket(path, 10*time.Millisecond, func(string, ...any) { mu.Lock(); logged++; mu.Unlock() })
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("returned before the socket was there")
	default:
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return once the socket was there")
	}
	mu.Lock()
	defer mu.Unlock()
	if logged != 1 {
		t.Errorf("said %d times that the socket is missing, want once", logged)
	}
}

// The Tailscale app has no socket: its bind waits only for the address.
func TestTheAppWaitsForNoSocket(t *testing.T) {
	done := make(chan struct{})
	go func() {
		waitTailscaled("app", 10*time.Millisecond, func(string, ...any) { t.Error("waited for a socket") })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("waited for a socket")
	}
	dir, err := os.MkdirTemp("", "wt") // short: a unix socket's path is bounded
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	waited := make(chan struct{})
	go func() {
		waitTailscaled(path, 10*time.Millisecond, func(string, ...any) {})
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("a socket that is not there was not waited for")
	case <-time.After(50 * time.Millisecond):
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return once the socket was there")
	}
}

func TestLocalAPILineNamesNoToken(t *testing.T) {
	for _, c := range []struct{ socket, where, want string }{
		{"/var/run/tailscale/tailscaled.sock", "/var/run/tailscale/tailscaled.sock", "tailnet api: tailscaled's LocalAPI socket /var/run/tailscale/tailscaled.sock"},
		{"app", "127.0.0.1:49152", "tailnet api: the Tailscale app's LocalAPI on 127.0.0.1:49152"},
		{"app", "", "tailnet api: the Tailscale app's LocalAPI, not found yet: looked for on each request"},
	} {
		if got := localAPILine(c.socket, c.where); got != c.want {
			t.Errorf("%q %q: %q", c.socket, c.where, got)
		}
	}
}
