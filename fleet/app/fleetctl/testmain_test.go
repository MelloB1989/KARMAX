package fleetctl

import (
	"os"
	"testing"
)

// No test asks the real tailscaled, and FLEETCTL_TEST_AS_MAIN=1 makes the test
// binary stand in for fleetctl, so that a real rsync can run it as its -e.
func TestMain(m *testing.M) {
	os.Setenv("FLEETCTL_TAILSCALED", "off")
	if os.Getenv("FLEETCTL_TEST_AS_MAIN") == "1" {
		Main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}
