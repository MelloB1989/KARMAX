//go:build !windows

package hosts

import (
	"os"
	"syscall"
)

// LockFile waits for f's lock, which ends when f closes.
func LockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }
