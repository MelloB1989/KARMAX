package webhookchat

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// Where a channel posts comes from its configuration alone. A target only
// picks one of the configured addresses: it can come from a message or from a
// model, and neither may choose where KARMAX posts.

// destination is one configured webhook address, or why it can't be used.
type destination struct {
	url *url.URL
	bad error
}

// destinations reads the "url" and "url.<id>" settings, by id ("" for "url").
func destinations(settings map[string]string) map[string]destination {
	out := map[string]destination{}
	for k, v := range settings {
		id, named := strings.CutPrefix(k, "url.")
		if v = strings.TrimSpace(v); v == "" || !named && k != "url" {
			continue
		}
		if !named {
			id = ""
		}
		u, err := checkAddress(v)
		out[id] = destination{url: u, bad: err}
	}
	return out
}

// checkAddress accepts https, and http to this machine. Its errors never
// repeat the address, which holds a token.
func checkAddress(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("it is not a web address")
	}
	switch {
	case u.Scheme == "https", u.Scheme == "http" && isLocalHost(u.Hostname()):
		return u, nil
	case u.Scheme == "http":
		return nil, errors.New("it uses http, which is accepted only to localhost; use https")
	}
	return nil, errors.New("it is not an https address")
}

// settingOf names the setting a destination came from.
func settingOf(id string) string {
	if id == "" {
		return "url"
	}
	return "url." + id
}

// configured lists the ids a target may name.
func (c *Channel) configured() string {
	var ids []string
	for id := range c.dests {
		if id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return "this channel has no named chats (settings url.<id>)"
	}
	return "the configured ones are: " + strings.Join(ids, ", ")
}

// looksLikeAddress reports a target written as a web address, in any case.
func looksLikeAddress(target string) bool {
	return strings.Contains(target, "://") || strings.HasPrefix(target, "//")
}

// urlFor resolves a target to a configured address: the one its id names, the
// same address written out, or the default "url".
func (c *Channel) urlFor(target string) (*url.URL, error) {
	target = strings.TrimSpace(target)
	if looksLikeAddress(target) {
		for id, d := range c.dests {
			if d.url != nil && strings.TrimSpace(c.settings[settingOf(id)]) == target {
				return d.url, nil
			}
		}
		// The address is left out: it may hold a token.
		return nil, &comms.UnresolvedTargetError{Target: "(a web address)",
			Reason: "KARMAX posts only to addresses in the configuration; " + c.configured()}
	}
	id, ok := c.lookup(target)
	if !ok {
		if d, has := c.dests[""]; !has || c.space(d) != "" && strings.HasPrefix(target, "spaces/") {
			return nil, &comms.UnresolvedTargetError{Target: target, Reason: "no webhook url is configured for it; " + c.configured()}
		}
	}
	d := c.dests[id]
	if d.bad != nil {
		return nil, fmt.Errorf("%s: the setting %s can't be used: %w: %w", c.id, settingOf(id), d.bad, comms.ErrRejected)
	}
	return d.url, nil
}

// lookup finds the configured id a target names: "" is the default address,
// which an empty target means, as does the Google Chat space it posts to.
func (c *Channel) lookup(target string) (id string, ok bool) {
	for _, id := range []string{target, strings.TrimPrefix(target, "#")} {
		if _, ok := c.dests[id]; ok {
			return id, true
		}
	}
	d, ok := c.dests[""]
	return "", ok && c.space(d) == target
}

// space is the Google Chat space an address visibly posts to, or "".
func (c *Channel) space(d destination) string {
	if d.url == nil {
		return ""
	}
	_, rest, _ := strings.Cut(d.url.Path, "/spaces/")
	if rest, _, _ = strings.Cut(rest, "/"); rest == "" {
		return ""
	}
	return "spaces/" + rest
}

// FallsBack implements comms.Fallbacker: whether a post to a target goes to
// the default chat because the target is not configured, and whether the target
// is a chat that wrote here, which makes the post a reply to it.
func (c *Channel) FallsBack(target string) (fallback, reply bool) {
	target, _ = splitThread(strings.TrimSpace(target))
	if target == "" || looksLikeAddress(target) {
		return false, false
	}
	if _, ok := c.lookup(target); ok {
		return false, false
	}
	if _, err := c.urlFor(target); err != nil {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return true, c.heard[target]
}

// maxHeard bounds the chats remembered as having written here.
const maxHeard = 1000

func (c *Channel) hear(chat string) {
	if chat == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.heard) >= maxHeard || c.heard == nil {
		c.heard = map[string]bool{}
	}
	c.heard[chat] = true
}

// errAddress is a post refused before anything was sent.
var errAddress = errors.New("refused")

// newClient posts to public addresses, to this machine when the address says
// localhost, and to private ones only when the channel allows it. The address
// is checked as it is dialled, so a name can't resolve to something else later.
func newClient(allowPrivate bool) *http.Client {
	guarded := http.DefaultTransport.(*http.Transport).Clone()
	guarded.Proxy = nil
	guarded.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				ip, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				return checkIP(net.ParseIP(strings.SplitN(ip, "%", 2)[0]), isLocalHost(host), allowPrivate)
			}}
		return d.DialContext(ctx, network, addr)
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport{guarded: guarded, proxied: http.DefaultTransport, allowPrivate: allowPrivate},
		// Only to the same host, and only as the same post: a redirect that
		// turns it into a GET would look delivered.
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			first := via[0]
			if len(via) > 5 || next.Method != first.Method || next.URL.Scheme != first.URL.Scheme ||
				!strings.EqualFold(next.URL.Host, first.URL.Host) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// transport sends through the machine's proxy where one is set. The proxy then
// looks the name up, so only an address written as an IP can be checked here.
type transport struct {
	guarded, proxied http.RoundTripper
	allowPrivate     bool
}

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if p, err := http.ProxyFromEnvironment(r); err != nil || p == nil {
		return t.guarded.RoundTrip(r)
	}
	if ip := net.ParseIP(r.URL.Hostname()); ip != nil {
		if err := checkIP(ip, isLocalHost(r.URL.Hostname()), t.allowPrivate); err != nil {
			return nil, err
		}
	}
	return t.proxied.RoundTrip(r)
}

func isLocalHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// sharedSpace is carrier-grade NAT, which private networks such as Tailscale use.
var sharedSpace = net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

func checkIP(ip net.IP, local, allowPrivate bool) error {
	switch {
	case ip == nil, ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast():
		return fmt.Errorf("%w: its address is not one to post to", errAddress)
	case ip.IsLoopback():
		if !local {
			return fmt.Errorf("%w: its name leads to this machine; write localhost if that is meant", errAddress)
		}
	case (ip.IsPrivate() || sharedSpace.Contains(ip)) && !allowPrivate:
		return fmt.Errorf("%w: its address is private; set allow_private: \"true\" on the channel if that is meant", errAddress)
	}
	return nil
}

// withoutURL is an error of the HTTP client without the address it names.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// scrub takes a webhook address, and the parts of it that hold a token, out of
// what a platform answered.
func scrub(s string, u *url.URL) string {
	parts := []string{u.String(), u.RequestURI(), u.EscapedPath(), u.Path}
	for _, vs := range u.Query() {
		for _, v := range vs {
			parts = append(parts, v, url.QueryEscape(v))
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if len(seg) >= 16 {
			parts = append(parts, seg)
		}
	}
	if u.User != nil {
		pw, _ := u.User.Password()
		parts = append(parts, pw)
	}
	sort.Slice(parts, func(i, j int) bool { return len(parts[i]) > len(parts[j]) })
	for _, p := range parts {
		if len(p) >= 6 {
			s = strings.ReplaceAll(s, p, "[webhook address]")
		}
	}
	return s
}
