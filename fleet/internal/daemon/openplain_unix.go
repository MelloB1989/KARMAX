//go:build !windows

package daemon

import "syscall"

// openPlain follows no symbolic link and does not wait for a pipe's writer.
const openPlain = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
