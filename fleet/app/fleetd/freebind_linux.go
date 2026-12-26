//go:build linux

package fleetd

import (
	"errors"
	"syscall"
)

// freebind lets a socket bind an address this host does not have yet.
func freebind(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_IP, syscall.IP_FREEBIND, 1)
	})
	return errors.Join(err, serr)
}

// tailnetBind is freebind: tailscaled runs before fleetd on a Linux host.
func tailnetBind(string) func(string, string, syscall.RawConn) error { return freebind }
