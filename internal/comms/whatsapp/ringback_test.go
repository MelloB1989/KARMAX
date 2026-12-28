package whatsapp

import (
	"encoding/json"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// Calling back twice for the same reason is refused as a double, so the news
// of a missed call says what a wanted second try is marked with, while there
// is such a refusal.
func TestAMissedCallSaysHowToTryAgain(t *testing.T) {
	for _, once := range []string{"1", "0"} {
		t.Setenv("KARMAX_COMMS_SEND_ONCE", once)
		w := New("wa", "/nonexistent/wacli", "", "s3cret", zap.NewNop())
		w.routeIncomingCall(wacliWebhookEnvelope{Raw: json.RawMessage(`{"call_id":"c1","peer_jid":"15550100001@s.whatsapp.net"}`)})
		got := (<-w.inbox).Content
		if !strings.Contains(got, "call.start(") || !strings.HasSuffix(got, "Otherwise send a message.]") {
			t.Errorf("send once %s: %s", once, got)
		}
		if says := strings.Contains(got, "If nobody picks up, trying again later is a good reason for repeat: true."); says != (once == "1") {
			t.Errorf("send once %s: %s", once, got)
		}
	}
}
