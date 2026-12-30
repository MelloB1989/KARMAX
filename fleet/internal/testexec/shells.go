package testexec

import (
	"os/exec"
	"strings"
	"testing"
)

// Shells runs f with each shell that /bin/sh may be on a host of ours: this
// machine's own, dash, and bash 3.2, which is macOS's and parses what the
// newer ones parse, but for some: a case inside $( ) whose patterns have no
// opening bracket. One that is not here is skipped, and says so.
func Shells(t *testing.T, f func(t *testing.T, sh []string)) {
	t.Helper()
	t.Run("sh", func(t *testing.T) { f(t, []string{"/bin/sh"}) })
	t.Run("dash", func(t *testing.T) {
		p, err := exec.LookPath("dash")
		if err != nil {
			t.Skip("no dash here")
		}
		f(t, []string{p})
	})
	t.Run("bash 3.2", func(t *testing.T) {
		for _, name := range []string{"bash-3.2", "/bin/bash", "bash"} {
			p, err := exec.LookPath(name)
			if err != nil {
				continue
			}
			if v, _ := exec.Command(p, "--version").Output(); strings.Contains(string(v), "version 3.2") {
				f(t, []string{p, "--posix"})
				return
			}
		}
		t.Skip("no bash 3.2 here: what macOS's /bin/sh makes of this is not tested")
	})
}
