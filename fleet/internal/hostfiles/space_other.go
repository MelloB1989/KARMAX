//go:build !(linux || darwin || freebsd || openbsd || netbsd)

package hostfiles

func FreeSpace(string) int64 { return -1 }
