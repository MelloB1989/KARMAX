package github

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
)

// The source is in the suite; every check it cannot pass yet is a declared gap.
func TestGithubSourceConforms(t *testing.T) {
	commstest.Run(t, nil, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Unsupported("a notification names the repository thread, not the account that saw it, so two accounts share a conversation"),
		comms.CapAudience:        comms.Unsupported("a repository is never a DM, so a DM cannot be reported"),
		comms.CapUnknownAudience: comms.Unsupported("a repository is always public or private, never unknown"),
	}, "no fake provider for this source yet"))
}
