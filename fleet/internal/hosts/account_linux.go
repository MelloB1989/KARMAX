package hosts

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// passwdFile and groupFile list the accounts and groups (tests replace them).
var passwdFile, groupFile = "/etc/passwd", "/etc/group"

// ownGroup: the group of the file at p is the private one of the account uid,
// as many systems make for each, so that its right to write lets in nobody more.
func ownGroup(p string, fi fs.FileInfo, uid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	// With an access list the group's bits stand for all whom the list names.
	if _, err := syscall.Getxattr(p, "system.posix_acl_access", nil); !errors.Is(err, syscall.ENODATA) && !errors.Is(err, syscall.EOPNOTSUPP) {
		return false
	}
	passwd, err := os.ReadFile(passwdFile)
	if err != nil {
		return false
	}
	group, err := os.ReadFile(groupFile)
	return err == nil && onlyIn(string(passwd), string(group), uid, int(st.Gid))
}
