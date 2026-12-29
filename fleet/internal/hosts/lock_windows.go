//go:build windows

package hosts

import (
	"os"

	"golang.org/x/sys/windows"
)

// LockFile waits for f's lock, which ends when f closes.
func LockFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped))
}
