package daemon

import (
	"os"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// The test binary serves safegit's helper, as fleetd does: host-side
// scripts' git goes through it. Built with -race, each helper would sleep
// a second at a clean exit; GORACE set here says not to.
func TestMain(m *testing.M) {
	if g := os.Getenv("GORACE"); !strings.Contains(g, "atexit_sleep_ms") {
		os.Setenv("GORACE", strings.TrimSpace("atexit_sleep_ms=0 "+g))
	}
	safegit.ServeHelper()
	os.Exit(m.Run())
}
