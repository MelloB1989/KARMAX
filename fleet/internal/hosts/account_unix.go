//go:build unix

package hosts

import (
	"io/fs"
	"syscall"
)

// fileOwner is the account that owns a file (tests replace it).
var fileOwner = func(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
