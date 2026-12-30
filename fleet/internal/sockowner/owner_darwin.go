package sockowner

import (
	"net/netip"

	"golang.org/x/sys/unix"
)

func connOwner(local, remote netip.AddrPort) (int, error) {
	b, err := unix.SysctlRaw("net.inet.tcp.pcblist_n")
	if err != nil {
		return 0, err
	}
	return pcbOwner(b, local, remote)
}
