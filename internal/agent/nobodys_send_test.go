package agent

import (
	"testing"
	"time"
)

// A delegated session that answers the chat while a turn runs sends on record
// as nobody's turn: that is an answer, so the turn's own does not go too. A
// send on record as another turn's is still that turn's, and answers nothing.
func TestASendOfNobodysTurnAnswersTheChat(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	since := time.Now().Add(-2 * time.Second)

	b := &turnBatch{id: "mine"}
	l.recordSend(&turnBatch{id: nobodysTurn}, "whatsapp", "ana", "", "Ana, the report is out.", false)(true)
	r.shellSend("ana", "Ana, the report is out.")
	if !r.a.answeredSince(b, "ana", since, nil) {
		t.Fatal("a delegated session's answer was taken for another turn's: the chat hears it twice")
	}

	l.recordSend(&turnBatch{id: "other"}, "whatsapp", "bo", "", "Bo, see you at 5.", false)(true)
	r.shellSend("bo", "Bo, see you at 5.")
	if r.a.answeredSince(b, "bo", since, nil) {
		t.Fatal("another turn's late answer swallowed this turn's")
	}
}
