//go:build windows

package target

import (
	"os/exec"
	"time"
)

// EndGroup kills the command: Windows has no group to ask.
func EndGroup(cmd *exec.Cmd, _ time.Duration) error { return KillGroup(cmd) }
