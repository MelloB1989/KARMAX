package tui

import (
	"os"
	"testing"
	"time"
)

// The TUI shows times in the viewer's zone (time.Local); its tests, and
// their golden views, read the same on every machine in UTC. zoneEnv=IST
// is TestTimesShowInTheViewersZone run again in IST.
func TestMain(m *testing.M) {
	time.Local = time.UTC
	if os.Getenv(zoneEnv) == "IST" {
		time.Local = time.FixedZone("IST", 5*3600+1800)
	}
	os.Exit(m.Run())
}

const zoneEnv = "FLEET_TUI_TEST_ZONE"
