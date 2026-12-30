//go:build !linux && !darwin

package sockowner

import "net/netip"

func connOwner(_, _ netip.AddrPort) (int, error) { return 0, ErrNoOwner }
