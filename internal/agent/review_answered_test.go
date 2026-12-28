package agent

import (
	"testing"
	"time"
)

// The rule at answeredSince promises that in doubt a chat may hear an answer
// twice, but never none. These are sends of another turn that count as b's
// answer, so that b's own is never sent.
func TestReviewAnothersSendIsNotTheAnswerInDoubt(t *testing.T) {
	for name, c := range map[string]struct{ sent, unreadable bool }{
		"readable, sent":                         {sent: true},
		"sent, but the records cannot be read":   {sent: true, unreadable: true},
		"on record as failed, but it did arrive": {sent: false},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			l := r.a.laneSet()
			began := time.Now().Truncate(time.Second)
			b := &turnBatch{id: "mine"}
			l.tookSession(b, began, r.a.sentInSecond(began))
			l.recordSend(&turnBatch{id: "another"}, "whatsapp", "ana", "", "Ana, about something else.", false)(c.sent)
			r.shellSend("ana", "Ana, about something else.")
			if c.unreadable {
				if _, err := r.st.DB().Exec(`ALTER TABLE turn_sends RENAME TO gone`); err != nil {
					t.Fatal(err)
				}
			}
			if r.a.answeredSince(b, "ana", began, nil) {
				t.Error("another turn's send counts as the answer: the question gets none")
			}
		})
	}
}
