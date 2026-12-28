package slack

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

// A channel whose privacy was never listed is unknown, never public.
func TestASlackConversationSaysItsAudience(t *testing.T) {
	for _, tc := range []struct {
		c    conv
		want comms.Audience
	}{
		{conv{kind: "dm"}, comms.AudienceDM},
		{conv{kind: "group_dm"}, comms.AudienceGroup},
		{conv{kind: "channel", private: true}, comms.AudienceGroup},
		{conv{kind: "channel", public: true}, comms.AudiencePublic},
		{conv{kind: "channel"}, comms.AudienceUnknown},
	} {
		if got := tc.c.audience(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.c, got, tc.want)
		}
	}
}
