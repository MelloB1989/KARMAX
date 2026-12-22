//go:build !windows

package term

import "syscall"

// hup sends pid SIGHUP.
func hup(pid int) error { return syscall.Kill(pid, syscall.SIGHUP) }
