package hosts

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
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
