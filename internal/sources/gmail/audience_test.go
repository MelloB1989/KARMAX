package gmail

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

func TestAMailSaysWhoCanReadIt(t *testing.T) {
	own := map[string]bool{"me@example.com": true}
	if a := mailAudience(own, []string{"Me <me@example.com>"}, nil); a != comms.AudienceDM {
		t.Errorf("to me alone: %q", a)
	}
	if a := mailAudience(own, []string{"me@example.com"}, []string{"other@example.com"}); a != comms.AudienceGroup {
		t.Errorf("to me and another: %q", a)
	}
	if a := mailAudience(own, nil, nil); a != comms.AudienceUnknown {
		t.Errorf("no recipients listed: %q", a)
	}
}
