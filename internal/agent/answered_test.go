package agent

import (
	"fmt"
	"testing"
	"time"
)

// The table at answeredSince, whole: whose a send is on record, who had the
// session when it came, and what became of the send by its record.
func TestWhichSendIsTheAnswer(t *testing.T) {
	const mine, anothers, nobodys, none = "mine", "another", nobodysTurn, ""
	const me, another, nobody = "me", "another turn", "nobody"
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	n := 0
	for _, c := range []struct {
		record  string
		session map[string]bool // whether it is the answer
	}{
		{mine, map[string]bool{me: true, another: true, nobody: true}},
		{anothers, map[string]bool{me: false, another: false, nobody: false}},
		{nobodys, map[string]bool{me: true, another: true, nobody: true}},
		{none, map[string]bool{me: true, another: false, nobody: true}},
	} {
		for _, session := range []string{me, another, nobody} {
			for _, status := range []string{"sent", "sending", "failed"} {
				want := c.session[session]
				if c.record == none && status != "sent" {
					continue // no record, no status
				}
				if status == "failed" { // as if it were not on record
					want = session != another
				}
				t.Run(fmt.Sprintf("record %q, session of %s, %s", c.record, session, status), func(t *testing.T) {
					n++
					chat, words := fmt.Sprintf("chat-%d", n), "The report is out."
					began := time.Now().Truncate(time.Second)
					b := &turnBatch{id: mine}
					l.mu.Lock()
					l.holds = nil
					l.mu.Unlock()
					if session != nobody {
						l.tookSession(b, began, r.a.sentInSecond(began))
					}
					if session == another {
						l.tookSession(&turnBatch{id: anothers}, began, r.a.sentInSecond(began))
					}
					if c.record != none {
						done := l.recordSend(&turnBatch{id: c.record}, "whatsapp", chat, "", words, false)
						if status != "sending" {
							done(status == "sent")
						}
					}
					r.shellSend(chat, words)
					if got := r.a.answeredSince(b, chat, began, nil); got != want {
						t.Errorf("it is the answer: %v, want %v", got, want)
					}
				})
			}
		}
	}
}
