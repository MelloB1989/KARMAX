package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// The first turn leaves a send to the operator's turn after it. That one goes
// well, and so has no report of its own: the send is told of all the same.
func TestASendLeftToATurnThatReportsNothingIsToldOf(t *testing.T) {
	h := &heard{}
	released, quoted, firstEnded := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		onceReleased(a, func() { close(released); <-quoted })
	})
	r.session.mu.Lock()
	r.session.during = func(p string) {
		if strings.Contains(p, "operator question") {
			_ = r.a.commsSend("wa", "a-client", quoteSent)
			close(quoted)
			<-firstEnded
		}
	}
	r.session.mu.Unlock()
	order := posted("elsewhere", "an order")
	r.send(order)
	<-released
	asked := says(operatorChat, "operator question about the roof")
	r.send(asked)
	eventually(t, "the first turn is closed", func() bool { return r.statuses([]bus.Event{order})[store.TurnOK] == 1 })
	if got := toldOf(h, quoteSent); len(got) != 0 {
		t.Errorf("the first turn tells of the next one's send: %q", got)
	}
	close(firstEnded)
	eventually(t, "the second turn is closed", func() bool { return r.statuses([]bus.Event{asked})[store.TurnOK] == 1 })
	r.waitIdle()
	wantTheQuoteTold(t, h)
}

// A failed turn that sent something never says it is safe to send the message
// again: not when its send was told of before, not when the record of sends
// cannot be read or written, and not when its notice cannot go to the chat.
func TestAFailedTurnThatSentIsNeverSafeToSendAgain(t *testing.T) {
	sql := func(r *laneRig, q string) {
		if _, err := r.st.DB().Exec(q); err != nil {
			t.Error(err)
		}
	}
	for name, c := range map[string]struct {
		before, after func(r *laneRig)
		named         bool
	}{
		"told of before": {after: func(r *laneRig) { r.a.sentSince(time.Now().Add(-time.Minute), nil) }, named: true},
		"unreadable":     {after: func(r *laneRig) { sql(r, `ALTER TABLE channel_messages RENAME TO away`) }},
		"unwritten": {before: func(r *laneRig) {
			sql(r, `CREATE TRIGGER no_sends BEFORE INSERT ON turn_sends BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
			sql(r, `CREATE TRIGGER no_rows BEFORE INSERT ON channel_messages BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
		}},
		"no way to the chat": {before: func(r *laneRig) {
			r.a.SetStatusSend(func(_, _, _ string) error { return errors.New("the channel is down") })
		}, named: true},
	} {
		t.Run(name, func(t *testing.T) {
			var h heard
			r := laneAgent(t, "1ns", h.listen)
			r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
				if p == laneProbePrompt {
					return "OK", nil, nil
				}
				if c.before != nil {
					c.before(r)
				}
				done := r.a.laneSet().recordSend(r.onlyTurn(), "wa", "a-client", "", quoteSent, false)
				done(r.a.commsSend("wa", "a-client", quoteSent) == nil)
				if c.after != nil {
					c.after(r)
				}
				return "", nil, errors.New("all models failed")
			}}))
			r.failOn("operator question")
			r.send(says(operatorChat, "operator question about the roof"))
			eventually(t, "it is told of", func() bool { return len(toldOf(&h, "all models failed")) > 0 })
			if c.named {
				wantTheQuoteTold(t, &h)
			} else if got := toldOf(&h, "all models failed"); len(got) != 1 || strings.Contains(got[0], safeAgain) || !strings.Contains(got[0], "tell") && !strings.Contains(got[0], quoteSent) {
				t.Errorf("it says %q, want that nobody can tell", got)
			}
		})
	}
}

// The same without lanes, where only the record of messages knows of the send.
func TestASendToldOfBeforeIsNotForgottenWithoutLanes(t *testing.T) {
	r := laneAgent(t, "", nil)
	began := time.Now()
	_ = r.a.commsSend("wa", "a-client", quoteSent)
	r.a.sentSince(began, nil)
	if done, known := r.a.doneBy(turnInput{}, began, errors.New("down")); known {
		t.Errorf("it knows of all it did, which is %q", done)
	}
}

// A send is not left for long to a turn that goes on and on.
func TestASendIsNotLeftForLong(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	l := r.a.laneSet()
	began := time.Now()
	first, next := &turnBatch{id: "first"}, &turnBatch{id: "next"}
	l.tookSession(first, began, r.a.sentInSecond(began))
	l.tookSession(next, began, r.a.sentInSecond(began))
	_ = r.a.commsSend("wa", "a-client", quoteSent)
	if out, _, err := r.a.listSentBy(turnInput{batch: first}, began); len(out) != 0 || err == nil {
		t.Fatalf("the first turn lists %q (%v), want it left to the next", out, err)
	}
	if got := toldOf(&h, quoteSent); len(got) != 0 {
		t.Fatalf("told of at once: %q", got)
	}
	r.clock.advance(leftFor)
	eventually(t, "it is told of", func() bool { return len(toldOf(&h, quoteSent)) == 1 })
}

// A turn that ended with nothing to say lists what it sent, and that marks it as
// told: the notice names it all the same.
func TestWhatWasListedOnceIsStillNamed(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	began := time.Now()
	_ = r.a.commsSend("wa", "a-client", quoteSent)
	cause := &turnFailure{calls: []karmahelper.ToolCallRecord{{Name: "do.it"}}, err: errors.New("down")}
	in := turnInput{events: []bus.Event{says(operatorChat, "one")}, batch: &turnBatch{id: "b"}}
	in.done, _ = r.a.doneBy(in, began, cause)
	text := r.a.laneSet().actedText(in, began, &turnDid{}, cause)
	if strings.Count(text, quoteSent) != 1 || strings.Count(text, "do.it") != 1 {
		t.Errorf("it says %q, want the send and the call once each", text)
	}
}

// onlyTurn is the one turn at work.
func (r *laneRig) onlyTurn() *turnBatch {
	l := r.a.laneSet()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.atWork) != 1 {
		r.t.Errorf("%d turns at work, want 1", len(l.atWork))
	}
	for b := range l.atWork {
		return b
	}
	return &turnBatch{}
}

// Two turns send the same words to the same chat. Each has one of the two.
func TestTwoTurnsThatSendTheSameWordsHaveOneEach(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	l := r.a.laneSet()
	began := time.Now()
	rowsNow := func() []store.StoredChannelMessage {
		rows, err := r.st.ListOutboundSince(began, 50)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	turns := []*turnBatch{{id: "one"}, {id: "two"}}
	for _, b := range turns {
		now := time.Now()
		l.tookSession(b, now, r.a.sentInSecond(now))
		l.recordSend(b, "wa", "a-client", "", "it is ready", false)(r.a.commsSend("wa", "a-client", "it is ready") == nil)
	}
	rows := rowsNow()
	if len(rows) != 2 {
		t.Fatalf("%d on record, want 2", len(rows))
	}
	var ids []string
	for _, b := range turns {
		own, err := r.a.ownSends(b, began, rowsNow())
		if err != nil || len(own) != 1 {
			t.Fatalf("turn %s has %d of them (%v), want 1", b.id, len(own), err)
		}
		ids = append(ids, own[0].ID)
	}
	if ids[0] == ids[1] {
		t.Errorf("both turns have %s, and nobody the other", ids[0])
	}
}
