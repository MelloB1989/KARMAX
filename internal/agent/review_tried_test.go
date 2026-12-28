package agent

import (
	"testing"
	"time"
)

// The same words in one chat, on record as another turn's that failed and as
// somebody else's too. The failed one is matched last; it must still take the
// message that only it can stand for, in whatever order the two were recorded.
func TestReviewAnothersFailedSendIsMatchedLast(t *testing.T) {
	const words = "It is ready."
	for name, c := range map[string]struct {
		records []string // "<whose> <status>"
		came    int      // messages of these words in the chat
		want    int      // of them, b's answers
	}{
		"mine failed, another's failed, one came":     {[]string{"mine failed", "another failed"}, 1, 0},
		"nobody's failed, another's failed, one came": {[]string{"nobody failed", "another failed"}, 1, 0},
		"mine sent, another's failed, both came":      {[]string{"mine sent", "another failed"}, 2, 1},
		"the same, the other way round":               {[]string{"another failed", "mine sent"}, 2, 1},
		"nobody's sent, another's failed, one came":   {[]string{"another failed", "nobody sent"}, 1, 1},
		"nobody's sent, another's failed, both came":  {[]string{"another failed", "nobody sent"}, 2, 1},
		"another's failed, then sent again":           {[]string{"another failed", "another sent"}, 1, 0},
		"the same, and both came":                     {[]string{"another failed", "another sent"}, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			l := r.a.laneSet()
			began := time.Now().Truncate(time.Second)
			b := &turnBatch{id: "mine"}
			l.tookSession(b, began, r.a.sentInSecond(began))
			whose := map[string]string{"mine": "mine", "another": "another", "nobody": nobodysTurn}
			for _, rec := range c.records {
				var who, status string
				for i := range rec {
					if rec[i] == ' ' {
						who, status = rec[:i], rec[i+1:]
					}
				}
				l.recordSend(&turnBatch{id: whose[who]}, "whatsapp", "ana", "", words, false)(status == "sent")
			}
			for range c.came {
				r.shellSend("ana", words)
			}
			if got := len(r.a.repliesOf(b, "ana", began, nil)); got != c.want {
				t.Errorf("%d of %d messages count as b's answer, want %d", got, c.came, c.want)
			}
		})
	}
}
