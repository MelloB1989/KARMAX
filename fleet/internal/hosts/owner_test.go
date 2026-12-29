package hosts

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const stranger = 54321 // no account that runs a test

// owned makes the system say who holds a port.
func owned(t *testing.T, f func(local, remote netip.AddrPort) (int, error)) {
	t.Helper()
	old := ownerOf
	ownerOf = f
	closeProven()
	t.Cleanup(func() { ownerOf = old; closeProven() })
}

// boxAt is newBox at an address that was another's.
func boxAt(t *testing.T, at string, h http.HandlerFunc) *box {
	t.Helper()
	ln, err := net.Listen("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	b := &box{}
	b.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.heads, b.paths = append(b.heads, r.Header.Clone()), append(b.paths, r.URL.Path)
		b.mu.Unlock()
		h(w, r)
	}))
	_ = b.Listener.Close()
	b.Listener = ln
	b.Start()
	t.Cleanup(b.Close)
	return b
}

func TestAnotherAccountOnTheHostsPortGetsNoToken(t *testing.T) {
	b := emptyBook(t)
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	a := newBox(t, desk(tokA, ""))
	var uid atomic.Int64
	uid.Store(int64(os.Geteuid()))
	owned(t, func(_, _ netip.AddrPort) (int, error) { return int(uid.Load()), nil })
	st, err := b.Add(soon(t), Host{URL: a.URL})
	if err != nil || !a.saw(tokA) {
		t.Fatalf("%+v, %v, %q", st, err, a.tokens())
	}
	if st := b.Check(soon(t), st.ID); st.State != StateUp {
		t.Fatalf("%+v", st)
	}
	// It goes down, and somebody else takes its port.
	at := addr(a)
	a.Close()
	uid.Store(stranger)
	x := boxAt(t, at, desk("", ""))
	if st := b.Check(soon(t), st.ID); st.State != StateDenied || !strings.Contains(st.Why, "another account") || x.requests() != 0 {
		t.Fatalf("%+v, %d requests", st, x.requests())
	}
	if _, err := b.Add(soon(t), Host{URL: a.URL}); err == nil || !strings.Contains(err.Error(), "another account") || x.requests() != 0 {
		t.Fatalf("add: %v, %d requests", err, x.requests())
	}
	eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
		c, err := b.Conn(st.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := call(soon(t), c); err == nil || x.requests() != 0 {
			t.Fatalf("%v, %d requests", err, x.requests())
		}
	})
	// Root's is as good as one's own.
	uid.Store(0)
	if st := b.Check(soon(t), st.ID); st.State != StateUp || !x.saw(tokA) {
		t.Fatalf("%+v", st)
	}
}

func TestASavedTailnetsLoopbackAddressIsProvenToo(t *testing.T) {
	emptyBook(t)
	newTailscale(t, netA, map[string][]device{netA: nil})
	x := newBox(t, nil)
	if err := SaveFleet(Fleet{Tailnet: netA, URL: x.URL, Host: "box-a"}); err != nil {
		t.Fatal(err)
	}
	owned(t, func(_, _ netip.AddrPort) (int, error) { return stranger, nil })
	eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
		if err := call(soon(t), &Conn{Base: x.URL, Tailnet: netA, Token: tokA}); err == nil || x.requests() != 0 {
			t.Fatalf("%v, %d requests", err, x.requests())
		}
	})
	// What a person gives together with its token is not looked at.
	if err := (&Conn{Base: x.URL, Token: tokA}).Do("GET", "/v1/x", nil, nil); err != nil || !x.saw(tokA) {
		t.Fatalf("%v, %q", err, x.tokens())
	}
	// That connection is not used for the saved one.
	n := x.requests()
	if _, err := (&API{C: &Conn{Base: x.URL, Token: tokA}}).DeskWatch(soon(t), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := (&API{C: &Conn{Base: x.URL, Tailnet: netA, Token: tokA}}).DeskWatch(soon(t), ""); err == nil || x.requests() != n+1 {
		t.Fatalf("%v, %d requests", err, x.requests()-n)
	}
}

func TestThePortChangesHandsBetweenTheCheckAndTheRequest(t *testing.T) {
	b := emptyBook(t)
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var good atomic.Int64
	own := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { good.Add(1); desk(tokA, "")(w, r) })}
	var taken sync.Map
	own.ConnState = func(c net.Conn, st http.ConnState) {
		if st == http.StateNew {
			taken.Store(c.RemoteAddr().String(), true)
		}
	}
	go func() { _ = own.Serve(ln) }()
	at := ln.Addr().String()
	st, err := b.Add(soon(t), Host{URL: "http://" + at})
	if err != nil {
		t.Fatal(err)
	}
	n := good.Load()
	var x *box
	owned(t, func(local, _ netip.AddrPort) (int, error) {
		if x == nil { // the check has its answer, and now another has the port
			// A listener that closes drops the connections it has not taken yet.
			for end := time.Now().Add(ownerWait); ; time.Sleep(time.Millisecond) {
				if _, ok := taken.Load(local.String()); ok {
					break
				}
				if time.Now().After(end) {
					t.Error("the host did not take the connection")
					break
				}
			}
			_ = ln.Close()
			x = boxAt(t, at, desk("", ""))
			return os.Geteuid(), nil
		}
		return stranger, nil
	})
	c, err := b.Conn(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Do("GET", "/v1/whoami", nil, nil); err != nil || good.Load() != n+1 || x.requests() != 0 {
		t.Fatalf("%v, %d and %d requests", err, good.Load()-n, x.requests())
	}
	// The proven connection ends: the next one is looked at again.
	_ = own.Close()
	if err := c.Do("GET", "/v1/whoami", nil, nil); err == nil || x.requests() != 0 {
		t.Fatalf("%v, %d requests", err, x.requests())
	}
}

// The host ends before it took the connection, and another takes its port:
// the call fails, and the other is not asked.
func TestAConnectionThatNobodyTookIsNotMadeAnewToAnother(t *testing.T) {
	quiet(t)
	emptyBook(t)
	eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		at := ln.Addr().String()
		var x *box
		owned(t, func(_, _ netip.AddrPort) (int, error) {
			if x == nil {
				_ = ln.Close()
				x = boxAt(t, at, desk("", ""))
				return os.Geteuid(), nil
			}
			return stranger, nil
		})
		if err := call(soon(t), &Conn{Base: "http://" + at, Fleetd: true, Token: tokA}); err == nil || x == nil || x.requests() != 0 {
			t.Fatalf("%v, another has the port: %v", err, x != nil)
		}
	})
}

func TestAHostWhoseOwnerCannotBeToldGetsNoToken(t *testing.T) {
	b := emptyBook(t)
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	a := newBox(t, desk(tokA, ""))
	for _, why := range []error{errNoOwner, os.ErrPermission, errNotYet} {
		owned(t, func(_, _ netip.AddrPort) (int, error) { return 0, why })
		if _, err := b.Add(soon(t), Host{URL: a.URL}); err == nil || !strings.Contains(err.Error(), "cannot be told") || a.requests() != 0 {
			t.Fatalf("%v: %v, %d requests", why, err, a.requests())
		}
	}
}

func TestTheSystemSaysWhoHoldsAConnection(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("not told on " + runtime.GOOS)
	}
	for _, c := range [][2]string{{"127.0.0.1:0", "127.0.0.1"}, {"[::1]:0", "::1"}, {"[::]:0", "127.0.0.1"}} {
		ln, err := net.Listen("tcp", c[0])
		if err != nil {
			t.Logf("%s: %v", c[0], err)
			continue
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		conn, err := net.Dial("tcp", net.JoinHostPort(c[1], port))
		if err != nil {
			t.Fatal(err)
		}
		l, r := plainPort(conn.LocalAddr().(*net.TCPAddr).AddrPort()), plainPort(conn.RemoteAddr().(*net.TCPAddr).AddrPort())
		if uid, err := connOwner(l, r); runtime.GOOS == "linux" && !errors.Is(err, errNotYet) {
			t.Errorf("%v: %d, %v before it is accepted", c, uid, err)
		}
		in, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if uid, err := connOwner(l, r); err != nil || uid != os.Geteuid() {
			t.Errorf("%v: %d, %v", c, uid, err)
		}
		_, _, _ = in.Close(), conn.Close(), ln.Close()
	}
}

func TestTheTablesOfConnections(t *testing.T) {
	local, remote := netip.MustParseAddrPort("127.0.0.1:50000"), netip.MustParseAddrPort("127.0.0.1:7878")
	if binary.NativeEndian.Uint16([]byte{1, 0}) == 1 {
		const (
			head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
			own  = "   0: 0100007F:C350 0100007F:1EC6 01 00000000:00000000 00:00000000 00000000  1000        0 111 1\n"
			lis  = "   1: 0100007F:1EC6 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 112 1\n"
			end  = "   2: 0100007F:1EC6 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1001        0 113 1\n"
			new  = "   2: 0100007F:1EC6 0100007F:C350 01 00000000:00000000 00:00000000 00000000     0        0 0 1\n"
			six  = "   0: 0000000000000000FFFF00000100007F:1EC6 0000000000000000FFFF00000100007F:C350 01 00000000:00000000 00:00000000 00000000  1002        0 114 1\n"
		)
		if uid, err := tcpOwner(head+own+lis+end, local, remote); err != nil || uid != 1001 {
			t.Errorf("%d, %v", uid, err)
		}
		if uid, err := tcpOwner(head+six, local, remote); err != nil || uid != 1002 {
			t.Errorf("tcp6: %d, %v", uid, err)
		}
		for _, s := range []string{"", head + own + lis, head + new} {
			if uid, err := tcpOwner(s, local, remote); !errors.Is(err, errNotYet) {
				t.Errorf("%q: %d, %v", s, uid, err)
			}
		}
	}
	// macOS's list, made as xnu's headers have it.
	ne := binary.NativeEndian
	rec := func(n int, kind uint32) []byte {
		b := make([]byte, align8(n))
		ne.PutUint32(b, uint32(n))
		ne.PutUint32(b[4:], kind)
		return b
	}
	conn := func(from, to netip.AddrPort, v6 bool, uid uint32) (out []byte) {
		p, s := rec(104, xsoInpcb), rec(92, xsoSocket)
		binary.BigEndian.PutUint16(p[16:], to.Port())
		binary.BigEndian.PutUint16(p[18:], from.Port())
		p[44] = 1
		if v6 {
			p[44] = 2
		}
		f, l := to.Addr().As16(), from.Addr().As16()
		copy(p[48:], f[:])
		copy(p[64:], l[:])
		ne.PutUint32(s[64:], uid)
		return append(append(append(out, p...), s...), rec(208, 0x020)...)
	}
	l6, r6 := netip.MustParseAddrPort("[::1]:50000"), netip.MustParseAddrPort("[::1]:7878")
	list := rec(24, 3)
	list = append(list, conn(local, remote, false, 501)...)
	list = append(list, conn(remote, local, false, 502)...)
	list = append(list, conn(r6, l6, true, 503)...)
	list = append(list, rec(24, 3)...)
	if uid, err := pcbOwner(list, local, remote); err != nil || uid != 502 {
		t.Errorf("macOS: %d, %v", uid, err)
	}
	if uid, err := pcbOwner(list, l6, r6); err != nil || uid != 503 {
		t.Errorf("macOS, IPv6: %d, %v", uid, err)
	}
	for i := range len(list) { // cut anywhere, it names nobody else
		if uid, err := pcbOwner(list[:i], local, remote); err == nil && uid != 502 {
			t.Fatalf("cut at %d: %d", i, uid)
		}
	}
	if _, err := pcbOwner(list, local, r6); !errors.Is(err, errNotYet) {
		t.Errorf("macOS, not listed: %v", err)
	}
}
