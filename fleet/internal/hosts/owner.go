package hosts

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/sockowner"
)

// A port on loopback is anybody's who has an account on the machine. So a
// connection to a saved host there is used only when the system says that its
// other end belongs to this account, to root, or to the account that the person
// named for the host. That is asked of the very
// connection that the request then goes over.

var (
	errNotYet  = sockowner.ErrNotYet
	errNoOwner = sockowner.ErrNoOwner
)

// ownerWait is how long a program may take to accept a connection.
const ownerWait = 3 * time.Second

// ownerOf is the account at the other end of the connection from local to
// remote, both on this machine (tests replace it).
var ownerOf = sockowner.Owner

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

func plainPort(a netip.AddrPort) netip.AddrPort { return sockowner.Plain(a) }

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
