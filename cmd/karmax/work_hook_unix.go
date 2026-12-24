//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// ownGroup starts c in a session of its own: it has no terminal to ask a
// password on, and what it started goes with it when its time is up.
func ownGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
}
