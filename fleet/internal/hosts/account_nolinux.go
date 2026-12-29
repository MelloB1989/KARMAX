//go:build !linux

package hosts

import "io/fs"

// ownGroup: elsewhere the system's files do not list who is in a group.
func ownGroup(string, fs.FileInfo, int) bool { return false }
