//go:build !windows

package runtime

import (
	"os/exec"
	"syscall"
)

// detachProcess puts a helper the daemon starts in its own process group, so
// a daemon restart (launchd ends the daemon's group) does not take it down:
// the meet server must stay in the meeting while the daemon restarts.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
