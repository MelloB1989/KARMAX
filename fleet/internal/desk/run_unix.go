//go:build linux || darwin

package desk

import (
	"strings"

	"golang.org/x/sys/unix"
)

// rawTTY: an interactive program reads the terminal key by key (raw or cbreak); false when it cannot be read.
func rawTTY(tty string) bool {
	if !strings.HasPrefix(tty, "/dev/") {
		return false
	}
	fd, err := unix.Open(tty, unix.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	t, err := unix.IoctlGetTermios(fd, getTermios)
	return err == nil && t.Lflag&unix.ICANON == 0
}
