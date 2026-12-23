package gchat

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

func TestAChatSpaceTypeGivesItsAudience(t *testing.T) {
	for typ, want := range map[string]comms.Audience{"DIRECT_MESSAGE": comms.AudienceDM, "SPACE": comms.AudienceGroup,
		"GROUP_CHAT": comms.AudienceGroup, "": comms.AudienceUnknown, "OTHER": comms.AudienceUnknown} {
		if got := spaceAudience(typ); got != want {
			t.Errorf("spaceAudience(%q) = %q, want %q", typ, got, want)
		}
	}
}
