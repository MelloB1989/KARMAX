//go:build windows

package resources

import (
	"errors"
	"os/exec"
)

func ownGroup(*exec.Cmd) {}

func statfs(string) (int64, int64, error) {
	return 0, 0, errors.New("disk space is not read on this platform")
}
