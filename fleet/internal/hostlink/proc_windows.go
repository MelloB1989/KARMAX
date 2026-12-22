//go:build windows

package hostlink

import "os"

// ownedByUs skips the owner check: Windows has no uid.
func ownedByUs(os.FileInfo) bool { return true }

// running: pid is a live process (FindProcess opens it on Windows).
func running(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}

// terminate stops pid: Windows has no SIGTERM.
func terminate(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
		_ = p.Release()
	}
}
