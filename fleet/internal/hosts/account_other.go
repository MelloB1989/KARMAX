//go:build !unix

package hosts

import "io/fs"

var fileOwner = func(fs.FileInfo) (int, bool) { return 0, false }
