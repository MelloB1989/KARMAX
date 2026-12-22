//go:build windows

package term

import "os"

// hup kills pid: Windows has no SIGHUP.
func hup(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer p.Release()
	return p.Kill()
}
