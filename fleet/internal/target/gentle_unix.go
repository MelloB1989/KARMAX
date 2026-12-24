//go:build unix

package target

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// EndGroup asks a command's process group to stop, and kills what is left of
// it after grace. It returns once the group is gone or killed. It is for a
// command made by Gentle, whose Wait has not returned yet: until then no
// other process can have its group's number.
func EndGroup(cmd *exec.Cmd, grace time.Duration) error {
	if cmd.Process == nil {
		return nil
	}
	group := -cmd.Process.Pid
	if errors.Is(syscall.Kill(group, syscall.SIGTERM), syscall.ESRCH) {
		return os.ErrProcessDone
	}
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
			return nil
		}
	}
	_ = syscall.Kill(group, syscall.SIGKILL)
	return nil
}
