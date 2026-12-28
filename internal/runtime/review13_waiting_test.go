package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// A second question waits behind the first in its chat, a mail's turn writes
// there, and the process stops in the ordinary way. No model saw the second
// question, so nothing in the chat can be its answer.
func TestReview13AQuestionThatWaitedIsNotAnsweredByAMail(t *testing.T) {
	for name, ledger := range map[string]string{"ledger on": "1", "ledger off": ""} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COMMS_SEND_ONCE", ledger)
			w := newStopStart(t)
			rt, a, stop := w.start()
			w.ask(rt, a)
			q := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": "And tomorrow?"})
			q.ID = "second"
			must(t, rt.handTo(a, q))
			mail := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "mail", "body": theMail})
			mail.ID = "mail"
			must(t, rt.handTo(a, mail))
			waitUntil(t, "the mail's turn", func() bool { return w.status("mail") == store.TurnOK })
			stop()
			for _, id := range []string{"question", "second"} {
				row, _, err := w.rt.store.AgentTurnByEvent(id)
				must(t, err)
				if row.Status != store.TurnRunning {
					t.Fatalf("the stop left %s %s", id, row.Status)
				}
				if rt.turnAlreadySpoke(row) {
					t.Errorf("%s: the next start takes the mail for its answer and never answers it", id)
				}
			}
		})
	}
}
