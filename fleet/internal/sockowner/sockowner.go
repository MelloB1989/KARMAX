// Package sockowner says which account of this machine holds the other end of
// a TCP connection between two of its own addresses: fleetctl asks it before
// it sends a token to a port on loopback, and fleetd before it takes one from
// there (internal/hosts, internal/server).
package sockowner

import (
	"errors"
	"net/netip"
)

var (
	// ErrNotYet: nobody has taken the connection yet, or it is not listed.
	ErrNotYet = errors.New("no program has taken the connection")
	// ErrNoOwner: this system does not say whose a connection is.
	ErrNoOwner = errors.New("this system does not say which account holds a port")
)

// Owner is the account that holds the end at remote of the connection from
// local, both on this machine. On a system that does not say, ErrNoOwner.
func Owner(local, remote netip.AddrPort) (int, error) { return connOwner(Plain(local), Plain(remote)) }

// Plain is a as the system's tables list it: no IPv4 in IPv6, no zone.
func Plain(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap().WithZone(""), a.Port())
}
