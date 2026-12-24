package safety

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// maxRedirects is how many a guarded client follows, as net/http does.
const maxRedirects = 10

// NewClient is an HTTP client for addresses a loop or a registry chose. Every
// redirect passes CheckURL and allow, which may be nil, as the first address
// must before the caller sends it. Each connection is checked again as it is
// dialled, so a name that resolves to something else by then is refused too.
func NewClient(timeout time.Duration, allow func(host string) error) *http.Client {
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	direct.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: checkDial}).DialContext
	return &http.Client{
		Timeout:   timeout,
		Transport: guarded{direct: direct},
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("safety: stopped after %d redirects", maxRedirects)
			}
			if err := CheckURL(next.URL.String()); err != nil {
				return fmt.Errorf("redirect refused: %w", err)
			}
			if allow != nil {
				if err := allow(strings.ToLower(next.URL.Hostname())); err != nil {
					return fmt.Errorf("redirect refused: %w", err)
				}
			}
			return nil
		},
	}
}

// guarded dials for itself, checked, except where the machine has a proxy for
// the address: the proxy then resolves the name, and only CheckURL applies.
type guarded struct{ direct *http.Transport }

// proxyFor is a variable for tests.
var proxyFor = func(r *http.Request) (*url.URL, error) { return http.ProxyFromEnvironment(r) }

func (g guarded) RoundTrip(r *http.Request) (*http.Response, error) {
	if p, err := proxyFor(r); err != nil || p != nil {
		return http.DefaultTransport.RoundTrip(r)
	}
	return g.direct.RoundTrip(r)
}

func (g guarded) CloseIdleConnections() { g.direct.CloseIdleConnections() }

// checkDial sees the address a connection really goes to.
func checkDial(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	host, _, _ = strings.Cut(host, "%")
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("safety: %q is not an address", host)
	}
	return checkIP(ip)
}

// lookupIP is a variable for tests.
var lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}
