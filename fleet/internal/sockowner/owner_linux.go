package sockowner

import (
	"errors"
	"net/netip"
	"os"
)

func connOwner(local, remote netip.AddrPort) (int, error) {
	files := []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} // a server on [::] has its IPv4 connections in the second
	if remote.Addr().Is6() {
		files = files[1:]
	}
	err := error(ErrNoOwner) // ErrNoOwner only when no table says more (tcpOwner)
	for _, p := range files {
		b, rerr := os.ReadFile(p)
		if os.IsNotExist(rerr) {
			continue
		}
		if rerr != nil {
			return 0, rerr
		}
		uid, terr := tcpOwner(string(b), local, remote)
		switch {
		case terr == nil:
			return uid, nil
		case !errors.Is(terr, ErrNoOwner):
			err = terr
		}
	}
	return 0, err
}
