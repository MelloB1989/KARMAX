//go:build windows

package fleetctl

import (
	"os"

	"golang.org/x/sys/windows"
)

// lockFile waits for f's lock, which ends when f closes.
func lockFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped))
}
