//go:build windows

package browser

import (
	"os"
	"os/exec"
	"syscall"
)

// detach gives the browser its own process group, so a console signal sent to
// KARMAX does not close a window someone is signing into.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// pidExists reports whether pid is a process that can be opened.
func pidExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}
