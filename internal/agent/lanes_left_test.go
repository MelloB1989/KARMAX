package agent

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// What a start does with what the last one left.

// A process without lanes finished what they had waiting. With lanes again,
// it is not run a second time.
func TestWhatRanWhileLanesWereOffDoesNotRunAgain(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	release := r.busyWith()
	defer release()
	done, open := says(operatorChat, "asked before the rollback"), says(operatorChat, "and never answered")
	r.send(done, open)
	r.waitScreened(2)
	proc().dead.Store(true)
	if err := r.st.FinishAgentTurn(done.ID, store.TurnOK, ""); err != nil {
		t.Fatal(err)
	}
	r.reboot()
	r.waitIdle()
	all := strings.Join(r.session.turns(), "\n")
	if strings.Contains(all, "asked before the rollback") || !strings.Contains(all, "and never answered") {
		t.Fatalf("turns:\n%s", all)
	}
}

// What waited more than a day is not acted on, and that is said.
func TestWhatWaitedTooLongIsSaidNotDone(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	old, fresh := says(operatorChat, "from the day before yesterday"), says(operatorChat, "from just now")
	r.send(old)
	r.clock.advance(laneStale + time.Minute)
	r.send(fresh)
	r.restart()
	r.waitIdle()
	got := strings.Join(r.session.turns(), "\n")
	if strings.Contains(got, "day before yesterday") || !strings.Contains(got, "from just now") {
		t.Fatalf("turns:\n%s", got)
	}
	notes, _ := r.st.ListNotifications(5)
	if len(notes) != 1 || !strings.Contains(notes[0].Body, "day before yesterday") {
		t.Fatalf("told: %+v", notes)
	}
}

// failingReads fails the first reads of one kind.
type failingReads struct {
	laneStore
	open, sends atomic.Int32
}

var errLocked = errors.New("database is locked")

func (f *failingReads) OpenLanes(id string) ([]store.LaneEvent, []store.TurnBatch, error) {
	if f.open.Add(-1) >= 0 {
		return nil, nil, errLocked
	}
	return f.laneStore.OpenLanes(id)
}

func (f *failingReads) TurnSends(id string) ([]store.TurnSend, error) {
	if f.sends.Add(-1) >= 0 {
		return nil, errLocked
	}
	return f.laneStore.TurnSends(id)
}

// A locked database at the start strands nothing: the read is made again, and
// what comes in meanwhile runs, once.
func TestAReadThatFailsAtTheStartIsMadeAgain(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	left := says(operatorChat, "left waiting")
	r.send(left)
	f := &failingReads{laneStore: r.st}
	f.open.Store(2)
	r.a.laneDeps.store = f
	r.restart()
	r.send(posted("room", "new"))
	r.waitTurns(1)
	if err := r.a.Send(left); err != nil { // the bus may hand it over again
		t.Fatal(err)
	}
	eventually(t, "it runs", func() bool { r.clock.advance(laneRetry); return len(r.session.turns()) == 2 })
	r.waitIdle()
	r.clock.advance(time.Hour)
	time.Sleep(30 * time.Millisecond)
	if n := len(r.session.turns()); n != 2 || len(r.chats.all()) != 1 {
		t.Fatalf("%d turns, answers %q", n, r.chats.all())
	}
}

// An event that had its answer, handed over again while what was left is
// still unread, is left to that reading: only it knows of the answer.
func TestARepeatDuringTheReadIsNotNews(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	proc().arm("send-made", 0)
	e := says(operatorChat, "one question")
	r.send(e)
	eventually(t, "it died", proc().dead.Load)
	was := r.prepare
	var f *failingReads
	r.prepare = func(a *Agent) {
		was(a)
		f = &failingReads{laneStore: a.laneDeps.store}
		f.open.Store(1)
		a.laneDeps.store = f
	}
	r.reboot()
	if err := r.a.Send(e); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	r.clock.advance(laneRetry)
	r.waitIdle()
	if n := len(r.session.turns()); n != 0 || len(r.chats.all()) != 1 {
		t.Fatalf("%d turns, answers %q", n, r.chats.all())
	}
}

// Not knowing what a cut-off turn sent is no reason to answer twice.
func TestWhatATurnSentIsReadAgainToo(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	proc().arm("send-made", 0)
	r.send(says(operatorChat, "one question"))
	eventually(t, "it died", proc().dead.Load)
	was := r.prepare
	r.prepare = func(a *Agent) {
		was(a)
		f := &failingReads{laneStore: a.laneDeps.store}
		f.sends.Store(1)
		a.laneDeps.store = f
	}
	r.reboot()
	time.Sleep(50 * time.Millisecond)
	r.clock.advance(laneRetry)
	r.waitIdle()
	if n := len(r.session.turns()); n != 0 || len(r.chats.all()) != 1 {
		t.Fatalf("%d turns, answers %q", n, r.chats.all())
	}
}

// The clock was set back across a restart: nothing waits for it to catch up.
func TestAClockSetBackHoldsNothing(t *testing.T) {
	r := laneAgent(t, "5s", nil)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	now := r.clock.Now()
	r.clock.advance(time.Hour)
	r.send(posted("room", "before the clock was set"))
	r.clock.mu.Lock()
	r.clock.now = now
	r.clock.mu.Unlock()
	r.restart()
	r.waitScreened(1)
	r.clock.advance(5 * time.Second)
	r.waitTurns(1)
	r.waitIdle()
}

// Urgency outlives a restart: what the screener found is on disk.
func TestUrgencyOutlivesARestart(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	defer release()
	urgent := posted("boss", "the real one")
	urgent.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexUrgency: "0.99"}
	r.send(posted("room", "nothing much"))
	r.send(urgent)
	r.waitScreened(2) // and stored so: the next process does not screen them again
	r.reboot()
	if got := r.waitTurns(3); !strings.Contains(got[0], "the real one") {
		t.Fatalf("first was:\n%s", got[0])
	}
	r.waitIdle()
}

// The agent was stopped as an event reached it, and started again before the
// event was on disk: the new lanes take it.
func TestAnEventCaughtBetweenAStopAndAStartRuns(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	old := r.a.laneSet()
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.restart()
	eventually(t, "the disk has been read", func() bool {
		l := r.a.laneSet()
		l.mu.Lock()
		defer l.mu.Unlock()
		return !l.unread
	})
	if err := old.accept(says(operatorChat, "caught in between")); err != nil {
		t.Fatal(err)
	}
	r.waitTurns(1)
	r.waitIdle()
}

// noClose refuses only the closing of an event.
type noClose struct{ fullDisk }

func (d *noClose) CloseLaneEvent(string, string, string) error { return errLocked }

// The disk took an event only after its turn was over: it is stored finished,
// for a crash right then would run it again.
func TestAnEventStoredAfterItsTurnIsStoredFinished(t *testing.T) {
	var d *noClose
	r := laneAgent(t, "1ns", func(a *Agent) {
		d = &noClose{fullDisk{laneStore: a.store}}
		a.laneDeps.store = d
	})
	d.full.Store(true)
	r.session.during = func(string) { d.full.Store(true) }
	e := says(operatorChat, "uno")
	r.send(e)
	eventually(t, "an answer", func() bool { return len(r.chats.all()) == 1 })
	l := r.a.laneSet()
	eventually(t, "its turn is over", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.queues) == 0 })
	d.full.Store(false)
	r.clock.advance(laneRetry)
	st := ""
	eventually(t, "it is stored", func() bool {
		evs, _, err := r.st.OpenLanes("a")
		if err != nil || len(evs) != 0 {
			t.Fatalf("stored open: %+v %v", evs, err)
		}
		st, err = r.st.AddLaneEvent(store.LaneEvent{EventID: e.ID, AgentID: "a", Status: store.LaneDone})
		return err == nil && st == store.LaneClosed
	})
}

// A task took the request: the turn is not run again, by the journal's word
// or by the task's own.
func TestARequestATaskOwnsIsNotRunAgain(t *testing.T) {
	for _, by := range []string{"the journal", "the task"} {
		t.Run(by, func(t *testing.T) {
			r, proc := mortalAgent(t, "1ns")
			release := r.busyWith()
			one, two := says(operatorChat, "make the deck"), says(operatorChat, "with a cover")
			r.send(one, two)
			r.waitScreened(2)
			m := proc()
			r.session.mu.Lock()
			r.session.during = func(string) { m.dead.Store(true); m.park() }
			r.session.mu.Unlock()
			release()
			eventually(t, "it died", m.dead.Load)
			db := r.st.DB()
			if _, _, err := r.st.TakeOverRequest(store.Task{RequestID: two.ID, AgentID: "a", Title: "x", Goal: "y"}, "long"); err != nil {
				t.Fatal(err)
			}
			undo := `UPDATE agent_turns SET status = 'running' WHERE event_id = '` + two.ID + `'`
			if by == "the journal" {
				undo = `UPDATE tasks SET id = 'another'` // a request's task is found by its id
			}
			if _, err := db.Exec(undo); err != nil {
				t.Fatal(err)
			}
			r.reboot()
			r.waitIdle()
			for _, p := range r.session.turns() {
				if strings.Contains(p, "make the deck") {
					t.Fatalf("it ran again:\n%s", p)
				}
			}
		})
	}
}

// Another turn's message in the chat, on record as that turn's, is no answer
// to this one, however long after it began.
func TestAnothersSendIsNoAnswer(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	e := says(operatorChat, "never answered")
	r.send(e)
	start := time.Now().Add(-10 * time.Second)
	if err := r.st.StartTurnBatch(store.TurnBatch{ID: "mine", AgentID: "a", EventIDs: []string{e.ID}, Lanes: []string{"x"}, StartedAt: start}); err != nil {
		t.Fatal(err)
	}
	for i, sent := range []bool{true, false} { // the second was never closed
		id := fmt.Sprint("s", i)
		said := "the backup failed, " + id
		if err := r.st.BeginTurnSend(store.TurnSend{ID: id, BatchID: "other", ChannelID: "wa", Chat: operatorChat, Content: said, CreatedAt: start.Add(4 * time.Second)}); err != nil {
			t.Fatal(err)
		}
		if sent {
			_ = r.st.EndTurnSend(id, true)
		}
		if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "o" + id, ChannelID: operatorChat, ChannelType: "whatsapp", Direction: "outbound", Content: said}); err != nil {
			t.Fatal(err)
		}
	}
	r.restart()
	r.waitIdle()
	if n := len(r.session.turns()); n != 1 || len(r.chats.all()) != 1 {
		t.Fatalf("%d turns, answers %q", n, r.chats.all())
	}
}

// It said something on the way and died: it is not run again, and the
// operator is told what may be left.
func TestATurnCutOffAfterAnInterimMessageIsTold(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	release := r.busyWith()
	// The occupying turn runs alongside this one when the gate opens. Its batch
	// is open now; the crash below must not freeze the process before it has
	// finished and persisted, or a reboot would run it again.
	occupying := openBatches(t, r)
	r.send(says(operatorChat, "book the table"), says(operatorChat, "and cancel the flight"))
	r.waitScreened(2)
	m := proc()
	r.session.mu.Lock()
	r.session.during = func(string) {
		// Let the unrelated occupying turn finish and persist first, so the
		// crash cuts off only this turn.
		eventually(t, "the occupying turn finished", func() bool { return !anyOpen(r, occupying) })
		done := r.a.RecordSend("wa", operatorChat, "", "booking the table now")
		_ = r.a.commsSend("wa", operatorChat, "booking the table now")
		done(true)
		m.dead.Store(true)
		m.park()
	}
	r.session.mu.Unlock()
	release()
	eventually(t, "it died", m.dead.Load)
	r.reboot()
	r.waitIdle()
	notes, _ := r.st.ListNotifications(10)
	if len(r.session.turns()) != 0 || len(notes) != 1 || !inOrder(notes[0].Body, "booking the table now", "book the table", "cancel the flight") {
		t.Fatalf("%d turns, told %+v", len(r.session.turns()), notes)
	}
}

// Across a restart a message keeps for 15 minutes, as the router's do, and
// anything else for a day; at the limit exactly it is still acted on. What is
// dropped is named with its chat.
func TestARestartDropsAMessageAfterFifteenMinutesAndNamesItsChat(t *testing.T) {
	for name, c := range map[string]struct {
		waited time.Duration
		other  bool // not a message
		runs   bool
	}{
		"a message at the limit":         {waited: laneStaleSaid, runs: true},
		"off for 20 minutes":             {waited: 20 * time.Minute},
		"something else, 20 minutes old": {waited: 20 * time.Minute, other: true, runs: true},
		"something else, a day old":      {waited: laneStale + time.Second, other: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "1ns", nil)
			if err := r.a.Stop(); err != nil {
				t.Fatal(err)
			}
			e := says(operatorChat, "the message that waited")
			if c.other {
				e = posted("general", "the message that waited")
			}
			r.send(e)
			r.clock.advance(c.waited)
			r.restart()
			r.waitIdle()
			ran := strings.Contains(strings.Join(r.session.turns(), "\n"), "the message that waited")
			if ran != c.runs {
				t.Fatalf("ran: %v", ran)
			}
			notes, _ := r.st.ListNotifications(5)
			if c.runs {
				if len(notes) != 0 {
					t.Fatalf("told: %+v", notes)
				}
				return
			}
			if len(notes) != 1 || !strings.Contains(notes[0].Body, eventHeadline(e)) || !strings.Contains(notes[0].Body, r.a.fromWhere(e)+":") {
				t.Fatalf("told: %+v", notes)
			}
		})
	}
}
