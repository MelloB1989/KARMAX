//go:build windows

package lan

import "os"

// checkPrivate checks nothing on Windows: its file modes do not say who may
// read a file, and the owner is not a uid.
func checkPrivate(string, os.FileInfo) error { return nil }
