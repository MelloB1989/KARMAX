package sockowner

import (
	"net/netip"
	"os"
)

func connOwner(local, remote netip.AddrPort) (int, error) {
	files := []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} // a server on [::] has its IPv4 connections in the second
	if remote.Addr().Is6() {
		files = files[1:]
	}
	err := error(ErrNotYet)
	for _, p := range files {
		b, rerr := os.ReadFile(p)
		if os.IsNotExist(rerr) {
			continue
		}
		if rerr != nil {
			return 0, rerr
		}
		var uid int
		if uid, err = tcpOwner(string(b), local, remote); err == nil {
			return uid, nil
		}
	}
	return 0, err
}
