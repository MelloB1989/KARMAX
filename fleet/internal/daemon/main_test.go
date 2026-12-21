package daemon

import (
	"os"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// The test binary serves safegit's helper, as fleetd does: host-side
// scripts' git goes through it.
func TestMain(m *testing.M) {
	safegit.ServeHelper()
	os.Exit(m.Run())
}
