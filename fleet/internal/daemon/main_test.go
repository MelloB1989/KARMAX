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
	// Every test's git, its own and fleetd's, sees one identity and no host config: set once, so tests may run in parallel.
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "dev", "GIT_AUTHOR_EMAIL": "dev@example.com", "GIT_COMMITTER_NAME": "dev", "GIT_COMMITTER_EMAIL": "dev@example.com"} {
		os.Setenv(k, v)
	}
	safegit.ServeHelper()
	os.Exit(m.Run())
}
