package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
)

// A turn that went well sent something as the operator, and the record could not
// be read when it was to be reported. The report must not read that as "nothing
// was sent": the operator hears that something may have gone out, or hears of
// the message with a later report.
func TestReviewAReportWhoseSendsCannotBeReadIsNotSilent(t *testing.T) {
	for _, unread := range []bool{false, true} {
		name := map[bool]string{false: "readable", true: "unreadable for a moment"}[unread]
		t.Run(name, func(t *testing.T) {
			a := policyAgent(t, policy.Default())
			r := &laneRig{t: t, st: a.store}
			var got []string
			a.SetOperatorReport(func(text string) error { got = append(got, text); return nil })
			since := time.Now().Add(-time.Second)
			if err := a.store.SaveChannelMessage(store.StoredChannelMessage{ID: "r1", ChannelID: "a-client",
				ChannelType: "whatsapp", Direction: "outbound", Content: quoteSent}); err != nil {
				t.Fatal(err)
			}
			if unread {
				r.spoil("another-chat", "outbound")
			}
			a.deliverTurnReport(accountEvent(false), since, "Done.", nil)
			if unread {
				r.unspoil()
			}
			time.Sleep(1100 * time.Millisecond) // the record is kept to the second
			a.deliverTurnReport(accountEvent(false), time.Now(), "Done.", nil)
			if all := strings.Join(got, "\n"); all == "" {
				t.Error("a message went out as the operator, and nobody ever tells them")
			}
		})
	}
}
