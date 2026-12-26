//go:build !windows

package fleetctl

import (
	"os"
	"syscall"
)

// lockFile waits for f's lock, which ends when f closes.
func lockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }
