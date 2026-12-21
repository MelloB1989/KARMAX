//go:build !unix

package daemon

import (
	"errors"
	"os/exec"
)

// sandboxView refuses: fleetd runs view commands on a unix host only.
func sandboxView(*exec.Cmd) error {
	return errors.New("view commands run only on a unix fleetd")
}
