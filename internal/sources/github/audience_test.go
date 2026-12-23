package github

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

func TestAGitHubThreadSaysItsAudienceAndWhatWasAsked(t *testing.T) {
	if repoAudience(true) != comms.AudienceGroup || repoAudience(false) != comms.AudiencePublic {
		t.Error("repository visibility not reported")
	}
	for reason, want := range map[string]bool{"mention": true, "review_requested": true, "assign": true,
		"subscribed": false, "ci_activity": false, "author": false} {
		if askedOfUs(reason) != want {
			t.Errorf("askedOfUs(%q) = %v", reason, !want)
		}
	}
}
