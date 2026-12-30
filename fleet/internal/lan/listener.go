package lan

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

// Limits bounds the TLS handshakes a Listener runs. A field of 0 or less is
// its default.
type Limits struct {
	PerAddr   int           // most handshakes under way from one IP at once (default 4)
	PerMinute int           // most handshakes started from one IP in a minute (default 60)
	Total     int           // most handshakes under way at all (default 64)
	Timeout   time.Duration // one handshake's limit (default 5s)
}

// maxIPs is how many addresses a Listener keeps counts for; a new address
// past it is refused until old ones are forgotten.
const maxIPs = 4096

// Listener is a net.Listener whose Accept gives *tls.Conn whose handshake
// is done. Handshakes run on their own, within Limits; a connection over a
// limit is closed at once, before a byte is written.
type Listener struct {
	inner  net.Listener
	conf   *tls.Config
	lim    Limits
	maxIPs int
	now    func() time.Time

	out    chan *tls.Conn
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
	err    error

	mu        sync.Mutex
	ips       map[netip.Addr]*ipCount
	total     int // handshakes under way, or done and waiting for Accept
	peak      int // the most total was
	lastSweep time.Time
}

// ipCount is one address's handshakes.
type ipCount struct {
	active int       // under way now
	start  time.Time // the minute's start
	n      int       // started in that minute
}

// NewListener runs conf's handshakes on the connections inner accepts,
// within lim.
func NewListener(inner net.Listener, conf *tls.Config, lim Limits) *Listener {
	return newListener(inner, conf, lim, maxIPs, time.Now)
}

func newListener(inner net.Listener, conf *tls.Config, lim Limits, most int, now func() time.Time) *Listener {
	if lim.PerAddr <= 0 {
		lim.PerAddr = 4
	}
	if lim.PerMinute <= 0 {
		lim.PerMinute = 60
	}
	if lim.Total <= 0 {
		lim.Total = 64
	}
	if lim.Timeout <= 0 {
		lim.Timeout = 5 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &Listener{inner: inner, conf: conf, lim: lim, maxIPs: most, now: now,
		out: make(chan *tls.Conn), done: make(chan struct{}), ctx: ctx, cancel: cancel,
		ips: map[netip.Addr]*ipCount{}}
	go l.serve()
	return l
}

// Accept waits for a connection whose handshake is done, a *tls.Conn.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.out:
		return c, nil
	case <-l.done:
		return nil, l.closed()
	}
}

// Close stops the listener and every handshake under way.
func (l *Listener) Close() error {
	err := net.ErrClosed
	l.once.Do(func() {
		err = l.inner.Close()
		l.stop(net.ErrClosed)
	})
	return err
}

// Addr is the inner listener's address.
func (l *Listener) Addr() net.Addr { return l.inner.Addr() }

// stop ends the listener with err, which Accept then gives.
func (l *Listener) stop(err error) {
	l.mu.Lock()
	if l.err == nil {
		l.err = err
	}
	l.mu.Unlock()
	l.cancel()
	select {
	case <-l.done:
	default:
		close(l.done)
	}
}

func (l *Listener) closed() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// serve accepts connections until the inner listener closes.
func (l *Listener) serve() {
	var wait time.Duration
	for {
		c, err := l.inner.Accept()
		if err != nil {
			if l.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				l.once.Do(func() { l.stop(err) })
				return
			}
			// Out of files or the like: wait a little, as net/http does.
			wait = min(max(2*wait, 5*time.Millisecond), time.Second)
			select {
			case <-time.After(wait):
			case <-l.done:
				return
			}
			continue
		}
		wait = 0
		ip, ok := l.admit(c)
		if !ok {
			_ = c.Close()
			continue
		}
		go l.handshake(c, ip)
	}
}

// admit counts c's handshake in, or tells that it is over a limit.
func (l *Listener) admit(c net.Conn) (netip.Addr, bool) {
	ip := addrOf(c.RemoteAddr())
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.lim.Total {
		return ip, false
	}
	n := l.ips[ip]
	if n == nil {
		if len(l.ips) >= l.maxIPs || now.Sub(l.lastSweep) >= time.Minute {
			l.sweep(now)
		}
		if len(l.ips) >= l.maxIPs {
			return ip, false
		}
		n = &ipCount{start: now}
		l.ips[ip] = n
	}
	if now.Sub(n.start) >= time.Minute || now.Before(n.start) {
		n.start, n.n = now, 0
	}
	if n.active >= l.lim.PerAddr || n.n >= l.lim.PerMinute {
		return ip, false
	}
	n.active++
	n.n++
	l.total++
	l.peak = max(l.peak, l.total)
	return ip, true
}

// sweep forgets addresses with no handshake under way and none started in
// the last minute; l.mu is held.
func (l *Listener) sweep(now time.Time) {
	l.lastSweep = now
	for ip, n := range l.ips {
		if n.active == 0 && now.Sub(n.start) >= time.Minute {
			delete(l.ips, ip)
		}
	}
}

// release counts a handshake from ip out.
func (l *Listener) release(ip netip.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if n := l.ips[ip]; n != nil {
		n.active--
	}
}

// handshake runs c's handshake and hands the connection to Accept.
func (l *Listener) handshake(c net.Conn, ip netip.Addr) {
	defer l.release(ip)
	tc := tls.Server(c, l.conf)
	ctx, cancel := context.WithTimeout(l.ctx, l.lim.Timeout)
	err := tc.HandshakeContext(ctx)
	cancel()
	if err != nil {
		_ = tc.Close()
		return
	}
	select {
	case l.out <- tc:
	case <-l.done:
		_ = tc.Close()
	}
}

// addrOf is a remote address's IP; one that is not an IP counts as one
// address.
func addrOf(a net.Addr) netip.Addr {
	if t, ok := a.(*net.TCPAddr); ok {
		ip, _ := netip.AddrFromSlice(t.IP)
		return ip.Unmap()
	}
	if ap, err := netip.ParseAddrPort(a.String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}
