package lan

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// lanListener is a Listener on loopback with ServerTLS, whose connections
// an http.Server takes.
func lanListener(t *testing.T, lim Limits, most int, now func() time.Time) (*Listener, *host) {
	t.Helper()
	h := &host{}
	h.key, h.id = genKey(t)
	cert, _ := Certificate(h.key, time.Now())
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := newListener(inner, ServerTLS(cert, func(id string) bool { _, ok := h.known.Load(id); return ok }), lim, most, now)
	h.addr = l.Addr().String()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.served.Add(1)
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return l, h
}

// dialFrom opens a TCP connection to addr from src, and sends nothing.
func dialFrom(t *testing.T, src, addr string) net.Conn {
	t.Helper()
	d := net.Dialer{Timeout: 5 * time.Second}
	if src != "" {
		d.LocalAddr = &net.TCPAddr{IP: net.ParseIP(src)}
	}
	c, err := d.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// closed waits up to wait for the other side to close c, and gives how many
// bytes came and how long it took.
func closed(c net.Conn, wait time.Duration) (n int, took time.Duration, ok bool) {
	start := time.Now()
	_ = c.SetReadDeadline(start.Add(wait))
	b := make([]byte, 64)
	for {
		m, err := c.Read(b)
		n += m
		if err != nil {
			var ne net.Error
			return n, time.Since(start), !(errors.As(err, &ne) && ne.Timeout())
		}
	}
}

// counts is the listener's handshakes under way, and the addresses it keeps.
func (l *Listener) counts() (total, ips, peak int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, len(l.ips), l.peak
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

func needLoopback2(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("cannot use 127.0.0.2: %v", err)
	}
	_ = l.Close()
}

func TestListenerHalfOpenFlood(t *testing.T) {
	const conns = 1000
	timeout := time.Second
	lim := Limits{PerAddr: 4, PerMinute: 60, Total: 64, Timeout: timeout}
	l, h := lanListener(t, lim, maxIPs, time.Now)
	dk, did := genKey(t)
	h.known.Store(did, true)

	// fleetd's other listener, as on Tailscale and loopback.
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	osrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "here") })}
	go func() { _ = osrv.Serve(other) }()
	defer osrv.Close()

	type result struct {
		n    int
		took time.Duration
		ok   bool
	}
	results := make(chan result, conns)
	var wg sync.WaitGroup
	for range conns {
		c := dialFrom(t, "127.0.0.1", h.addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, took, ok := closed(c, 10*time.Second)
			results <- result{n, took, ok}
		}()
	}
	start := time.Now()
	resp, err := (&http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}).Get("http://" + other.Addr().String() + "/")
	if err != nil {
		t.Fatalf("the other listener during the flood: %v", err)
	}
	_ = resp.Body.Close()
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the other listener took %v during the flood", took)
	}
	if total, _, _ := l.counts(); total > lim.PerAddr {
		t.Fatalf("%d handshakes under way from one address", total)
	}

	wg.Wait()
	close(results)
	var fast, slow int
	for r := range results {
		switch {
		case !r.ok:
			t.Fatal("a half-open connection was not closed within 10s")
		case r.n != 0:
			t.Fatalf("%d bytes were written to a half-open connection", r.n)
		case r.took < timeout/2:
			fast++
		default:
			slow++
			if r.took < timeout*8/10 {
				t.Fatalf("a handshake was cut after %v, before its time", r.took)
			}
		}
	}
	_, _, peak := l.counts()
	t.Logf("closed at once %d, after the timeout %d, most at once %d", fast, slow, peak)
	if slow < 1 || slow > lim.PerMinute || fast < conns-lim.PerMinute {
		t.Fatalf("closed at once %d, after the timeout %d", fast, slow)
	}
	if peak > lim.PerAddr {
		t.Fatalf("%d handshakes were under way from one address", peak)
	}
	waitFor(t, "no handshakes", func() bool { total, _, _ := l.counts(); return total == 0 })

	// A device still comes in from the same address.
	conf, _ := ClientTLS(dk, h.id)
	if body, err := h.get(conf); err != nil || body != "ok" {
		t.Fatalf("after the flood: %q, %v", body, err)
	}
}

func TestListenerTotal(t *testing.T) {
	lim := Limits{PerAddr: 100, PerMinute: 1000, Total: 3, Timeout: 300 * time.Millisecond}
	l, h := lanListener(t, lim, maxIPs, time.Now)
	var cs []net.Conn
	for range 20 {
		cs = append(cs, dialFrom(t, "", h.addr))
	}
	fast := 0
	for _, c := range cs {
		n, took, ok := closed(c, 5*time.Second)
		if !ok || n != 0 {
			t.Fatalf("closed %v, %d bytes", ok, n)
		}
		if took < 150*time.Millisecond {
			fast++
		}
	}
	if _, _, peak := l.counts(); peak != 3 {
		t.Fatalf("most at once %d, want 3", peak)
	}
	if fast < 17 {
		t.Fatalf("%d closed at once, want 17", fast)
	}
}

func TestListenerPerMinute(t *testing.T) {
	c := &clock{t: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	lim := Limits{PerAddr: 100, PerMinute: 3, Total: 100, Timeout: 100 * time.Millisecond}
	l, h := lanListener(t, lim, maxIPs, c.now)
	for range 3 {
		dialFrom(t, "", h.addr)
	}
	waitFor(t, "3 handshakes", func() bool { _, _, peak := l.counts(); return peak == 3 })
	if n, took, ok := closed(dialFrom(t, "", h.addr), 5*time.Second); !ok || n != 0 || took > 50*time.Millisecond {
		t.Fatalf("the 4th in a minute: closed %v after %v, %d bytes", ok, took, n)
	}
	waitFor(t, "the timeouts", func() bool { total, _, _ := l.counts(); return total == 0 })
	if _, took, _ := closed(dialFrom(t, "", h.addr), 5*time.Second); took > 50*time.Millisecond {
		t.Fatal("the minute's count was forgotten too soon")
	}
	c.add(61 * time.Second)
	dk, did := genKey(t)
	h.known.Store(did, true)
	conf, _ := ClientTLS(dk, h.id)
	if body, err := h.get(conf); err != nil || body != "ok" {
		t.Fatalf("a minute on: %q, %v", body, err)
	}
}

func TestListenerForgetsIdleAddresses(t *testing.T) {
	needLoopback2(t)
	c := &clock{t: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	lim := Limits{Timeout: 100 * time.Millisecond}
	l, h := lanListener(t, lim, 1, c.now)
	dialFrom(t, "127.0.0.1", h.addr)
	waitFor(t, "a handshake", func() bool { total, _, _ := l.counts(); return total == 1 })
	if n, took, ok := closed(dialFrom(t, "127.0.0.2", h.addr), 5*time.Second); !ok || n != 0 || took > 50*time.Millisecond {
		t.Fatalf("a new address over the cap: closed %v after %v", ok, took)
	}
	waitFor(t, "the timeout", func() bool { total, _, _ := l.counts(); return total == 0 })
	c.add(61 * time.Second)
	dk, did := genKey(t)
	h.known.Store(did, true)
	conf, _ := ClientTLS(dk, h.id)
	tr := &http.Transport{Proxy: nil, TLSClientConfig: conf, DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}}).DialContext}
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("https://" + h.addr + "/")
	if err != nil {
		t.Fatalf("after the idle address was forgotten: %v", err)
	}
	_ = resp.Body.Close()
	tr.CloseIdleConnections()
	if _, ips, _ := l.counts(); ips != 1 {
		t.Fatalf("%d addresses kept, want 1", ips)
	}
}

func TestListenerClose(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	k, _ := genKey(t)
	cert, _ := Certificate(k, time.Now())
	l := NewListener(inner, ServerTLS(cert, func(string) bool { return true }), Limits{Timeout: 10 * time.Second})
	if l.Addr().String() != inner.Addr().String() {
		t.Fatal("Addr is not the inner listener's")
	}
	half := dialFrom(t, "", l.Addr().String())
	waitFor(t, "a handshake", func() bool { total, _, _ := l.counts(); return total == 1 })
	accepted := make(chan error, 1)
	go func() {
		_, err := l.Accept()
		accepted <- err
	}()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-accepted:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept after Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Accept did not return after Close")
	}
	if _, took, ok := closed(half, 5*time.Second); !ok || took > 2*time.Second {
		t.Fatal("Close did not end the handshake under way")
	}
	if _, err := net.DialTimeout("tcp", l.Addr().String(), time.Second); err == nil {
		t.Fatal("the inner listener still accepts")
	}
}

func TestListenerGivesDoneTLSConns(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hk, hid := genKey(t)
	dk, did := genKey(t)
	cert, _ := Certificate(hk, time.Now())
	l := NewListener(inner, ServerTLS(cert, func(id string) bool { return id == did }), Limits{})
	defer l.Close()
	conf, _ := ClientTLS(dk, hid)
	go func() {
		c, err := tls.Dial("tcp", l.Addr().String(), conf)
		if err == nil {
			_, _ = c.Write([]byte("x"))
			time.Sleep(100 * time.Millisecond)
			_ = c.Close()
		}
	}()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tc, ok := c.(*tls.Conn)
	if !ok {
		t.Fatalf("Accept gave a %T", c)
	}
	cs := tc.ConnectionState()
	if id, ok := PeerKeyID(&cs); !ok || id != did {
		t.Fatalf("peer %q %v", id, ok)
	}
}
