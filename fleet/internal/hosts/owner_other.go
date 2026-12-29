//go:build !linux && !darwin

package hosts

import "net/netip"

func connOwner(_, _ netip.AddrPort) (int, error) { return 0, errNoOwner }
