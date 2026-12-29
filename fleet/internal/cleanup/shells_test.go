package cleanup

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

func TestTheScriptParsesInEveryShell(t *testing.T) {
	t.Parallel()
	testexec.Shells(t, func(t *testing.T, sh []string) {
		c := exec.Command(sh[0], append(sh[1:], "-n")...)
		c.Stdin = strings.NewReader(Script)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%v %s", err, out)
		}
	})
}
