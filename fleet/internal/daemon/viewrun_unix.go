//go:build unix

package daemon

import (
	"os"
	"os/exec"
	"syscall"
)

// sandboxView runs cmd in its own process group, killed whole at the
// timeout, and as nobody when fleetd is root.
func sandboxView(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 65534, Gid: 65534, NoSetGroups: true}
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	return nil
}
