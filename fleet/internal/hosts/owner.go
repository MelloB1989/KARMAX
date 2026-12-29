package hosts

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A port on loopback is anybody's who has an account on the machine. So a
// connection to a saved host there is used only when the system says that its
// other end belongs to this account, to root, or to the account that the person
// named for the host. That is asked of the very
// connection that the request then goes over.

var (
	// errNotYet: nobody has taken the connection yet, or it is not listed.
	errNotYet = errors.New("no program has taken the connection")
	// errNoOwner: this system does not say whose a connection is.
	errNoOwner = errors.New("this system does not say which account holds a port")
)

// ownerWait is how long a program may take to accept a connection.
const ownerWait = 3 * time.Second

// ownerOf is the account at the other end of the connection from local to
// remote, both on this machine (tests replace it).
var ownerOf = connOwner

// proveOwner is nil when c's other end is this account's, root's, or that of
// the account which at allows.
func proveOwner(ctx context.Context, c net.Conn, at place) error {
	local, ok1 := c.LocalAddr().(*net.TCPAddr)
	remote, ok2 := c.RemoteAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return &heldBack{StateDenied, "whose program answers there cannot be told, so no token is sent"}
	}
	l, r := plainPort(local.AddrPort()), plainPort(remote.AddrPort())
	ctx, cancel := context.WithTimeout(ctx, ownerWait)
	defer cancel()
	for {
		uid, err := ownerOf(l, r)
		switch {
		case err == nil && (uid == 0 || uid == os.Geteuid() || uid == at.also):
			return nil
		case err == nil:
			name := accountName(uid)
			return &heldBack{StateDenied, fmt.Sprintf("another account of this machine, %s (uid %d), holds %s, not yours or root's, so no token is sent there; start your own host again, or end that program%s", name, uid, r, strings.ReplaceAll(at.fix, accountHere, name))}
		case !errors.Is(err, errNotYet):
			return &heldBack{StateDenied, fmt.Sprintf("whose program answers at %s cannot be told, so no token is sent there: %v", r, err)}
		}
		select {
		case <-ctx.Done():
			return &heldBack{StateDenied, fmt.Sprintf("whose program answers at %s cannot be told, so no token is sent there: the system lists no program of this machine that took the connection", r)}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func plainPort(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap().WithZone(""), a.Port())
}

// provenHTTP keeps the connections to hosts on this machine, those that one
// further account may hold apart from the others. They share no transport with
// connections that nobody looked at, or a request could go over one of those.
var provenHTTP struct {
	sync.Mutex
	by map[int]*http.Transport
}

// proven is what carries a request to a host on this machine instead of next.
func proven(next http.RoundTripper, also int) http.RoundTripper {
	if t, ok := next.(*http.Transport); ok && t.DisableKeepAlives {
		return next // each request has a connection of its own, see dialTo
	}
	provenHTTP.Lock()
	defer provenHTTP.Unlock()
	t := provenHTTP.by[also]
	if t == nil {
		t = &http.Transport{DialContext: dialTo(&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}), MaxIdleConnsPerHost: 8,
			IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: 3 * time.Second, MaxResponseHeaderBytes: 64 << 10}
		if provenHTTP.by == nil {
			provenHTTP.by = map[int]*http.Transport{}
		}
		provenHTTP.by[also] = t
	}
	return t
}

func closeProven() {
	provenHTTP.Lock()
	defer provenHTTP.Unlock()
	for _, t := range provenHTTP.by {
		t.CloseIdleConnections()
	}
}

// tcpOwner finds in a table of /proc/net/tcp or tcp6 the account that holds
// the end at remote of the connection from local.
func tcpOwner(table string, local, remote netip.AddrPort) (int, error) {
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 10 || f[3] != "01" { // established
			continue
		}
		if a, ok := procAddr(f[1]); !ok || a != remote {
			continue
		}
		if a, ok := procAddr(f[2]); !ok || a != local {
			continue
		}
		if f[9] == "0" { // no inode: not accepted, and its uid 0 is not root
			return 0, errNotYet
		}
		return strconv.Atoi(f[7])
	}
	return 0, errNotYet
}

// procAddr reads an address of those tables: words of 32 bits as the machine has them.
func procAddr(s string) (netip.AddrPort, bool) {
	h, p, _ := strings.Cut(s, ":")
	b, err := hex.DecodeString(h)
	port, perr := strconv.ParseUint(p, 16, 16)
	if err != nil || perr != nil || len(b)%4 != 0 {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(b); i += 4 {
		binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
	}
	ip, ok := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(ip.Unmap(), uint16(port)), ok
}

// The records of macOS's net.inet.tcp.pcblist_n (xnu, bsd/netinet/in_pcb.h and
// bsd/sys/socketvar.h): each begins with its length and kind, and the socket's
// record follows its connection's.
const (
	xsoSocket = 0x001
	xsoInpcb  = 0x010
)

// pcbOwner is tcpOwner for that list.
func pcbOwner(b []byte, local, remote netip.AddrPort) (int, error) {
	ne := binary.NativeEndian
	if len(b) < 24 {
		return 0, errNoOwner
	}
	found := false
	for at := align8(int(ne.Uint32(b))); at >= 24 && at+8 <= len(b); {
		n, kind := int(ne.Uint32(b[at:])), ne.Uint32(b[at+4:])
		if n <= 24 || at+n > len(b) { // the list ends with a head like its first
			break
		}
		r := b[at : at+n]
		switch {
		case kind == xsoInpcb && n >= 80:
			end := func(ip4, ip6, port int) netip.AddrPort {
				ip := netip.AddrFrom16([16]byte(r[ip6 : ip6+16])).Unmap()
				if r[44]&1 != 0 { // INP_IPV4
					ip = netip.AddrFrom4([4]byte(r[ip4 : ip4+4]))
				}
				return netip.AddrPortFrom(ip, binary.BigEndian.Uint16(r[port:]))
			}
			found = end(76, 64, 18) == remote && end(60, 48, 16) == local
		case kind == xsoSocket && found:
			if n < 68 {
				return 0, errNoOwner
			}
			return int(ne.Uint32(r[64:])), nil
		}
		at += align8(n)
	}
	return 0, errNotYet
}

func align8(n int) int { return (n + 7) &^ 7 }
