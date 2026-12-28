package fleetctl

import (
	"os"
	"os/exec"
	"testing"
)

// People run fleetctl on all three (scripts/dist.sh), and the suite runs on one.
func TestFleetctlBuildsForEverySystem(t *testing.T) {
	if testing.Short() {
		t.Skip("builds fleetctl three times")
	}
	for _, system := range []string{"windows", "darwin", "linux"} {
		t.Run(system, func(t *testing.T) {
			build := exec.Command("go", "build", "-o", os.DevNull, "../../cmd/fleetctl")
			build.Env = append(os.Environ(), "GOOS="+system, "CGO_ENABLED=0", "GOFLAGS=")
			if out, err := build.CombinedOutput(); err != nil {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}
