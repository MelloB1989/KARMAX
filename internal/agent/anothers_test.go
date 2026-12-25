package agent

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A message is another's only when that is proven.
func TestAMessageIsAnothersOnlyWhenThatIsProven(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	at := t0.Add(10*time.Second + 500*time.Millisecond)
	run := func(batch string, from, to time.Duration, live bool) store.TurnRun {
		r := store.TurnRun{BatchID: batch, Started: t0.Add(from), Live: live}
		if to >= 0 {
			r.Ended = t0.Add(to)
		}
		return r
	}
	const open = -1
	sure := ownCalls{batch: "mine", sure: true}
	for _, c := range []struct {
		name string
		mine ownCalls
		runs []store.TurnRun
		want bool
	}{
		{"no call ran: nothing proves it", sure, nil, false},
		{"another turn's call ran", sure, []store.TurnRun{run("theirs", 9*time.Second, 11*time.Second, true)}, true},
		{"a call of nobody ran", sure, []store.TurnRun{run(nobodysTurn, 9*time.Second, 11*time.Second, true)}, true},
		{"a call of nobody still runs", sure, []store.TurnRun{run(nobodysTurn, 0, open, true)}, true},
		{"an own call ran too", sure, []store.TurnRun{run(nobodysTurn, 0, open, true), run("mine", 9*time.Second, 11*time.Second, true)}, false},
		{"an own call still runs", sure, []store.TurnRun{run(nobodysTurn, 0, open, true), run("mine", 0, open, true)}, false},
		{"an own call ended a second before", sure, []store.TurnRun{run(nobodysTurn, 0, open, true), run("mine", 8*time.Second, 9*time.Second+100*time.Millisecond, true)}, false},
		{"an own call began a second after", sure, []store.TurnRun{run(nobodysTurn, 0, open, true), run("mine", 11*time.Second+100*time.Millisecond, 12*time.Second, true)}, false},
		{"an own call two seconds away", sure, []store.TurnRun{run(nobodysTurn, 0, open, true), run("mine", 7*time.Second, 8*time.Second, true)}, true},
		{"another call ended the second before", sure, []store.TurnRun{run("theirs", 8*time.Second, 9*time.Second+900*time.Millisecond, true)}, false},
		{"another call began the second after", sure, []store.TurnRun{run("theirs", 11*time.Second, 12*time.Second, true)}, false},
		{"an open call of a dead process", sure, []store.TurnRun{run(nobodysTurn, 0, open, false)}, false},
		{"an own open call of a dead process", sure, []store.TurnRun{run("theirs", 9*time.Second, 11*time.Second, true), run("mine", 10*time.Second, open, false)}, false},
		{"an own call could not be recorded", ownCalls{batch: "mine", sure: true, unrecorded: true}, []store.TurnRun{run("theirs", 9*time.Second, 11*time.Second, true)}, false},
		{"the turn has it on record, failed or not", ownCalls{batch: "mine", sure: true, onRecord: true}, []store.TurnRun{run("theirs", 9*time.Second, 11*time.Second, true)}, false},
		{"its harness may have sent from its shell", ownCalls{batch: "mine"}, []store.TurnRun{run("theirs", 9*time.Second, 11*time.Second, true)}, false},
	} {
		if got := anothers(at, c.mine, c.runs); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
