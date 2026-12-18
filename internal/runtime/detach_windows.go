//go:build windows

package runtime

import "os/exec"

// detachProcess is a no-op on windows.
func detachProcess(cmd *exec.Cmd) {}
