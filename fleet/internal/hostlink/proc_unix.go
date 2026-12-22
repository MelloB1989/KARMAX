//go:build !windows

package hostlink

import (
	"os"
	"syscall"
)

// ownedByUs: fi is fleetd's user's.
func ownedByUs(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Getuid()
}

// running: pid is a live process.
func running(pid int) bool { return syscall.Kill(pid, 0) == nil }

// terminate asks pid to stop.
func terminate(pid int) { _ = syscall.Kill(pid, syscall.SIGTERM) }
