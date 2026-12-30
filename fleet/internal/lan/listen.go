package lan

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// tailnet4 and tailnet6 are Tailscale's address ranges.
var (
	tailnet4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnet6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// CheckListen tells whether fleetd may listen on addr for its local
// network: an IPv4 address in a private range, or all addresses when every
// one of ifaces is private, loopback, link-local or the tailnet's. The
// error says why not.
func CheckListen(addr string, ifaces func() ([]net.Addr, error)) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("lan.listen %q is not an address and port: %v", addr, err)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("lan.listen %q: the port must be a number from 1 to 65535", addr)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		return checkAll(addr, ifaces)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("lan.listen %q: give an IPv4 address, not a name", addr)
	}
	switch {
	case !ip.Is4():
		return fmt.Errorf("lan.listen %q: IPv6 is not taken, only a private IPv4 address", addr)
	case ip.IsLoopback():
		return fmt.Errorf("lan.listen %q: a loopback address is not on the local network", addr)
	case !ip.IsPrivate():
		return fmt.Errorf("lan.listen %q: not a private address (10/8, 172.16/12 or 192.168/16)", addr)
	}
	return nil
}

// checkAll refuses a listener on all addresses when an interface has an
// address that is not private, loopback, link-local or the tailnet's.
func checkAll(addr string, ifaces func() ([]net.Addr, error)) error {
	if ifaces == nil {
		ifaces = net.InterfaceAddrs
	}
	as, err := ifaces()
	if err != nil {
		return fmt.Errorf("lan.listen %q: the interfaces cannot be read: %v", addr, err)
	}
	for _, a := range as {
		ip, ok := ipOf(a)
		if !ok {
			return fmt.Errorf("lan.listen %q: interface address %q cannot be read", addr, a.String())
		}
		if !inside(ip) {
			return fmt.Errorf("lan.listen %q listens on every address, and %s is not private: give a private address instead", addr, ip)
		}
	}
	return nil
}

// inside tells whether an interface address is one the local listener may
// be reached on.
func inside(ip netip.Addr) bool {
	ip = ip.Unmap()
	switch {
	case ip.IsLoopback(), ip.IsLinkLocalUnicast():
		return true
	case ip.Is4():
		return ip.IsPrivate() || tailnet4.Contains(ip) && onTailscale(ip)
	}
	return tailnet6.Contains(ip)
}

// onTailscale tells whether a 100.64/10 address is on Tailscale's own
// interface (tailscale0 on Linux): the same range is an ISP's carrier-grade
// NAT too, which other customers reach. Tests replace it.
var onTailscale = func(ip netip.Addr) bool {
	ifs, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, i := range ifs {
		if !strings.HasPrefix(i.Name, "tailscale") {
			continue
		}
		as, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range as {
			if got, ok := ipOf(a); ok && got.Unmap() == ip {
				return true
			}
		}
	}
	return false
}

// ipOf is the address of an interface's address.
func ipOf(a net.Addr) (netip.Addr, bool) {
	var s string
	switch v := a.(type) {
	case *net.IPNet:
		ip, ok := netip.AddrFromSlice(v.IP)
		return ip, ok
	case *net.IPAddr:
		ip, ok := netip.AddrFromSlice(v.IP)
		return ip, ok
	default:
		s = a.String()
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr(), true
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(s))
	return ip, err == nil
}
