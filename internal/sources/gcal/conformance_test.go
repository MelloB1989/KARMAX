package gcal

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
)

// The source is in the suite; every check it cannot pass yet is a declared gap.
func TestGcalSourceConforms(t *testing.T) {
	commstest.Run(t, nil, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAudience: comms.Unsupported("a calendar event has no DM, mention or thread"),
	}, "no fake provider for this source yet"))
}
