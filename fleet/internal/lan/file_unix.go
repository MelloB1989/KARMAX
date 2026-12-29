//go:build !windows

package lan

import (
	"fmt"
	"os"
	"syscall"
)

// checkPrivate refuses a file that others may read or write, or that
// another user owns.
func checkPrivate(path string, fi os.FileInfo) error {
	if p := fi.Mode().Perm(); p&0o077 != 0 {
		return fmt.Errorf("%s may be read or written by others (mode %#o): it must be 0600", path, p)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: its owner cannot be read", path)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by this user (uid %d)", path, st.Uid, os.Getuid())
	}
	return nil
}
