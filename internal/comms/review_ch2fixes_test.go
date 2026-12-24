package comms

import (
	"context"
	"testing"
	"time"
)

// After a send whose outcome is unknown the operator answers "No. Do not send
// it again." Any whole sentence of theirs counts as operator_words, so "No"
// lets the repeat through: the double message the guard is for.
func TestReviewCh2FixesTheOperatorsNoLetsTheRepeatThrough(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	lost := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct{ said, quoted string }{
		{"No. Do not send it again.", "No."},
		{"Thanks. Did it reach Omar?", "Thanks"},
		{"Do not send it again!", "Do not send it again"}, // the whole message, the opposite wish
	} {
		ctx := WithOperatorSaid(context.Background(), []Said{{Text: c.said, At: lost.Add(time.Minute)}})
		ctx, _ = AskedAgain(ctx, "whatsapp_send_message", map[string]any{"to": "x", "text": "hi",
			"repeat": true, "repeat_reason": "the operator asked", "operator_words": c.quoted})
		if askedInWords(ctx, lost) {
			t.Errorf("the operator said %q; quoting %q sends it again", c.said, c.quoted)
		}
	}
}
