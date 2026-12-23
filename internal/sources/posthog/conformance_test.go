package posthog

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
)

// alarm is why an alarm has no conversation checks: it belongs to no
// conversation, on purpose.
const alarm = "an alarm belongs to no conversation, on purpose"

// The source is in the suite; every check it cannot pass yet is a declared gap.
func TestPosthogSourceConforms(t *testing.T) {
	commstest.Run(t, nil, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Unsupported(alarm),
		comms.CapAudience:        comms.Unsupported(alarm),
		comms.CapUnknownAudience: comms.Unsupported(alarm),
	}, "no fake provider for this source yet"))
}
