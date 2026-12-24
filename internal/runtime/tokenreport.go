package runtime

import (
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
)

// TokenReport says which channels take messages over a webhook without a token
// to check them by: the ones KARMAX_COMMS_REQUIRE_TOKEN=1 locks out. It says
// nothing of the tokens themselves.
func TokenReport(channels []config.ChannelConfig, whatsappSecret string) []string {
	var open []string
	hooks := 0
	for _, ch := range channels {
		var fix string
		switch ch.Type {
		case "webhook":
			hooks++
			if ch.Settings["inbound_token"] == "" {
				fix = "set inbound_token in its settings, and send it with every post"
			}
		case "whatsapp":
			hooks++
			if whatsappSecret == "" {
				fix = "set WHATSAPP_WEBHOOK_SECRET, the same as the wacli webhook's --secret"
			}
		}
		if fix != "" {
			open = append(open, "  "+ch.ID+" ("+ch.Type+"): "+fix)
		}
	}
	switch {
	case hooks == 0:
		return []string{"Webhook channel tokens: no channel needs one"}
	case len(open) == 0 && comms.RequireToken():
		return []string{"Webhook channel tokens: OK, and required"}
	case len(open) == 0:
		return []string{"Webhook channel tokens: OK, KARMAX_COMMS_REQUIRE_TOKEN=1 locks no channel out"}
	case comms.RequireToken():
		return append([]string{"Webhook channel tokens: MISSING, these channels refuse every post:"}, open...)
	}
	return append([]string{"Webhook channel tokens: MISSING, KARMAX_COMMS_REQUIRE_TOKEN=1 would lock these channels out:"}, open...)
}
