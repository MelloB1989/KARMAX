package hosts

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// addAs is the command that saves p at the port and scheme of base.
func addAs(p tailnet.Peer, base string) string {
	return fmt.Sprintf("%s hosts add %s", Program, urlOf(p, base))
}

func urlOf(p tailnet.Peer, base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	name := strings.ToLower(p.DNSName)
	if name == "" {
		ip, _ := p.IPv4()
		name = ip.String()
	}
	at := url.URL{Scheme: u.Scheme, Host: name}
	if port := u.Port(); port != "" {
		at.Host = net.JoinHostPort(name, port)
	} else if strings.Contains(name, ":") {
		at.Host = "[" + name + "]"
	}
	return at.String()
}

// oneOf is what to type for each of l, with its full name, address and owner.
func oneOf(l []tailnet.Peer, base string) string {
	var out []string
	for _, p := range l {
		ip, _ := p.IPv4()
		out = append(out, fmt.Sprintf("for %s (%s, %s): %s", strings.ToLower(p.DNSName), ip, cmp.Or(p.Login, strings.Join(p.Tags, " "), "owner not known"), addAs(p, base)))
	}
	return strings.Join(out, "; ")
}

// Several is an error when it is not clear which device a person means by the
// host of base: it names each that it could be, and none is taken.
func Several(st *tailnet.Status, base string) error {
	u, err := url.Parse(base)
	if err != nil {
		return nil
	}
	name := u.Hostname()
	l := st.Named(name)
	if !strings.Contains(strings.TrimSuffix(name, "."), ".") {
		if l = st.Alike(name); len(l) == 0 {
			l = st.Claims(name)
		}
	}
	switch _, ok := st.Device(name); {
	case len(l) == 0, len(l) == 1 && ok:
		return nil
	case len(l) == 1:
		return &heldBack{StateDenied, fmt.Sprintf("Tailscale calls no device of this tailnet %s; if this one is meant, type its full name: %s", name, oneOf(l, base))}
	}
	return &heldBack{StateDenied, fmt.Sprintf("%d devices could be meant by %s, and none was taken; %s", len(l), name, oneOf(l, base))}
}

// Lost says that Tailscale knows no one device at f's address, and what to
// type to save the host anew; "" when it knows it.
func Lost(st *tailnet.Status, f Fleet) string {
	u, err := url.Parse(f.URL)
	if err != nil {
		return ""
	}
	if _, ok := loopback(f.URL); ok {
		return ""
	}
	named := st.Named(u.Hostname())
	if len(named) == 1 {
		return ""
	}
	why := fmt.Sprintf("Tailscale knows no device at %s, so no token is sent there", f.URL)
	if len(named) > 1 {
		return fmt.Sprintf("Tailscale knows %d devices at %s, so no token is sent there; to save it anew, %s", len(named), f.URL, oneOf(named, f.URL))
	}
	for _, p := range append([]tailnet.Peer{st.Self}, st.Peers...) {
		if f.Device != "" && p.ID == f.Device {
			return fmt.Sprintf("it is called %s in Tailscale now, so no token is sent to %s; to go on with it: %s", strings.ToLower(p.DNSName), f.URL, addAs(p, f.URL))
		}
	}
	if l := st.Alike(u.Hostname()); len(l) > 0 {
		return fmt.Sprintf("%s; to save it anew, %s", why, oneOf(l, f.URL))
	}
	if f.Device != "" {
		why = fmt.Sprintf("its device is not on the tailnet any more: Tailscale knows none at %s, so no token is sent there", f.URL)
	}
	port := ""
	if p := u.Port(); p != "" {
		port = ":" + p
	}
	return fmt.Sprintf("%s. A token goes only to a device that Tailscale names, and which one this was it cannot tell: find its name with tailscale status, then type, with that name for NAME: %s hosts add %s://NAME%s", why, Program, u.Scheme, port)
}

// lost is Lost for h, "" while Tailscale does not say.
func (b *Book) lost(h *record) string {
	if h.Reach != ReachTailnet {
		return ""
	}
	st, err := b.tailscale(false)
	if err != nil || st.Tailnet != h.Tailnet {
		return ""
	}
	return Lost(st, h.fleet())
}
