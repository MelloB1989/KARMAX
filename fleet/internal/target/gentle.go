package target

import (
	"os/exec"
	"time"
)

// Gentle is HardenCtx for a command that must tidy up as it ends, as git its
// lock files: when its context ends, its whole process group is asked to stop
// (EndGroup), and killed only when it is still there after grace. Wait then
// returns within WaitDelay, whoever still holds a pipe.
func Gentle(cmd *exec.Cmd, grace time.Duration) *exec.Cmd {
	Harden(cmd)
	cmd.Cancel = func() error { return EndGroup(cmd, grace) }
	return cmd
}
