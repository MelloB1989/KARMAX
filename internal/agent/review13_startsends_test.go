package agent

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func (r *r10Rig) journalled(e bus.Event, at time.Time) store.AgentTurn {
	r.t.Helper()
	raw, _ := json.Marshal(e)
	row := store.AgentTurn{ID: "t-" + e.ID, AgentID: "a", EventID: e.ID, EventKind: string(e.Kind), EventJSON: string(raw), Attempt: 1, StartedAt: at}
	if _, err := r.st.StartAgentTurn(row); err != nil {
		r.t.Fatal(err)
	}
	return row
}

// What a start looks at: the chat's last twenty messages.
func (r *r10Rig) spokeAtStart(row store.AgentTurn, chat string) bool {
	r.t.Helper()
	msgs, err := r.st.ListChannelMessages(chat, 20)
	if err != nil {
		r.t.Fatal(err)
	}
	var said []store.StoredChannelMessage
	for _, m := range msgs {
		if m.Direction == "outbound" && !m.CreatedAt.Before(row.StartedAt.Truncate(time.Second)) {
			said = append(said, m)
		}
	}
	return SpokeBeforeStart(r.st, zap.NewNop(), row, said)
}

// The turn gave its answer and was still delivering when the process gave up
// waiting. The stop counts the answer and leaves the row open for the start to
// close. The start must count it too.
func TestReview13AnAnswerTheStopCountsCountsAtTheStart(t *testing.T) {
	for name, c := range map[string]struct {
		turn  string // the ledger's
		later bool   // the ledger's row is gone, as six hours after the send
		other func(*r10Rig, time.Time)
	}{
		"from a shell, another turn waits in the journal": {other: func(r *r10Rig, at time.Time) {
			e := accountEvent(false)
			e.ID = "waits"
			r.journalled(e, at)
		}},
		"its own, started again after the ledger let go of it": {turn: "mine", later: true, other: func(r *r10Rig, at time.Time) {
			e := accountEvent(false)
			e.ID = "waits"
			r.journalled(e, at)
		}},
		"control: nobody beside": {other: func(*r10Rig, time.Time) {}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
			e := says("op-1", "what is due today?")
			e.ID = "mine"
			row := r.journalled(e, time.Now())
			c.other(r, time.Now())
			w := r.cutWork(e)
			r.wentOut("o", "op-1", "Two invoices.", time.Now())
			r.inLedger("k", comms.SendRecord{Target: "op-1", Text: "Two invoices.", Turn: c.turn, State: comms.SendSent, At: time.Now()})
			w.modelDone()
			r.a.endTurns(time.Now())
			if got, _, _ := r.st.AgentTurnByEvent("mine"); got.Status != store.TurnRunning {
				t.Fatalf("the stop left it %s", got.Status)
			}
			if !r.a.spokeInChat(w) {
				t.Fatal("the stop does not count it")
			}
			if c.later {
				if err := r.st.KVDelete("comms.sends", "k"); err != nil {
					t.Fatal(err)
				}
			}
			if !r.spokeAtStart(row, "op-1") {
				t.Error("the stop counted the answer, the start does not: it is given twice")
			}
		})
	}
}
