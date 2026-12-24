package runtime

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
)

func TestTheReportNamesTheChannelsWithoutAToken(t *testing.T) {
	channels := []config.ChannelConfig{
		{ID: "team", Type: "webhook", Settings: map[string]string{"inbound_token": "sesame"}},
		{ID: "bridge", Type: "webhook"},
		{ID: "wa", Type: "whatsapp"},
		{ID: "sl", Type: "slack"},
	}
	t.Setenv("KARMAX_COMMS_REQUIRE_TOKEN", "")
	got := strings.Join(TokenReport(channels, ""), "\n")
	for _, want := range []string{"would lock these channels out", "bridge (webhook): set inbound_token", "wa (whatsapp): set WHATSAPP_WEBHOOK_SECRET"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "team") || strings.Contains(got, "sl (") || strings.Contains(got, "sesame") {
		t.Errorf("it names a channel that is fine, or a token:\n%s", got)
	}
	if got := strings.Join(TokenReport(channels[:1], ""), "\n"); !strings.Contains(got, "locks no channel out") {
		t.Errorf("every channel has a token, and it says:\n%s", got)
	}
	t.Setenv("KARMAX_COMMS_REQUIRE_TOKEN", "1")
	if got := strings.Join(TokenReport(channels, "s"), "\n"); !strings.Contains(got, "refuse every post") || strings.Contains(got, "wa (") {
		t.Errorf("with the token required it says:\n%s", got)
	}
}
