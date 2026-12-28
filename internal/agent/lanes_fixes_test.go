package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// setTo moves a clock as setting the time does: nothing falls due by it.
func (c *fakeClock) setTo(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(by)
	for id, t := range c.timers {
		t.at = t.at.Add(by)
		c.timers[id] = t
	}
}

// A message that was answered, though its turn was never closed, is done
// however long KARMAX was off. One nobody answered is too old by then.
func TestAnAnsweredMessageIsNeverTooOld(t *testing.T) {
	for step, answered := range map[string]bool{"send-made": true, "claimed": false} {
		t.Run(step, func(t *testing.T) {
			r, proc := mortalAgent(t, "1ns")
			proc().arm(step, 0)
			r.send(says(operatorChat, "please book the table"))
			eventually(t, "it died", proc().dead.Load)
			r.clock.advance(laneStaleSaid + time.Minute)
			r.reboot()
			r.waitIdle()
			notes, _ := r.st.ListNotifications(5)
			if told := len(notes) > 0; told == answered || len(r.session.turns()) != 0 {
				t.Fatalf("answered %v: %d turns, told %+v", answered, len(r.session.turns()), notes)
			}
			if !answered && !strings.Contains(notes[0].Body, "please book the table") {
				t.Fatalf("told %+v", notes)
			}
		})
	}
}

// sentAndFailed has the fallback send the quote and fail, for a turn that is
// asked about failing.
func (r *laneRig) sentAndFailed(failing string, evs ...bus.Event) {
	r.t.Helper()
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		_ = r.a.commsSend("wa", "a-client", "the quote")
		return "", nil, errors.New("all models failed")
	}}))
	release := r.busyWith()
	r.send(evs...)
	r.waitScreened(len(evs))
	r.failOn(failing)
	release()
	eventually(r.t, "all closed", func() bool { return r.statuses(evs)[store.TurnFailed] == len(evs) })
	r.waitIdle()
}

// What a shared turn over other people's messages sent is told truly, the
// messages by chat without their words, and "do it" finds them.
func TestAFailedSharedTurnOverSourceMessagesCanBeTakenUp(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	at := time.Date(2026, 12, 24, 10, 2, 0, 0, time.Local)
	var evs []bus.Event
	for i, w := range []string{"order forty widgets", "cancel the van", "call the plumber", "zebra crossing"} {
		evs = append(evs, postedAt("room", "Dana", w, at.Add(time.Duration(i)*time.Minute)))
	}
	r.sentAndFailed("zebra", evs...)

	said := h.all()
	notice := said[len(said)-1]
	for _, s := range said {
		if strings.Contains(s, "couldn't finish") {
			notice = s
		}
	}
	if !strings.Contains(notice, "the quote") || strings.Contains(notice, "on record as sent") {
		t.Errorf("what was sent is not told:\n%s", notice)
	}
	if !strings.Contains(notice, "4 messages in Slack (acct), room from Dana, 10:02–10:05") {
		t.Errorf("the chat is not named:\n%s", notice)
	}
	if strings.Contains(notice, "widgets") || strings.Contains(notice, "zebra") {
		t.Errorf("another's words are repeated:\n%s", notice)
	}

	r.recovered()
	n := len(r.session.turns())
	r.send(says(operatorChat, "do it"))
	p := r.waitTurns(n + 1)[n]
	if !inOrder(p, "failed part-way", "Why: ", "all models failed", "order forty widgets", "zebra crossing", "Do not send these again", "the quote", "do it") {
		t.Errorf("the turn is asked:\n%s", p)
	}
	r.waitIdle()
	r.closeAllOpen()
	r.send(says(operatorChat, "thank you"))
	if p := r.waitTurns(n + 2)[n+1]; strings.Contains(p, "failed part-way") {
		t.Errorf("told again:\n%s", p)
	}
	r.waitIdle()
}

// A colleague's next message is not told what others wrote elsewhere.
func TestOnlyTheOperatorIsToldOfAFailureElsewhere(t *testing.T) {
	r := laneAgent(t, "1ns", (&heard{}).listen)
	r.sentAndFailed("zebra", posted("room", "order forty widgets"), posted("room", "zebra crossing"))
	r.recovered()
	n := len(r.session.turns())
	r.send(posted("another room", "good morning"))
	if p := r.waitTurns(n + 1)[n]; strings.Contains(p, "widgets") || strings.Contains(p, "failed part-way") {
		t.Errorf("another conversation is told:\n%s", p)
	}
	r.waitIdle()
}

func postedAt(conv, person, text string, at time.Time) bus.Event {
	msgN++
	e := sources.Event{Source: "slack", Account: "acct", Key: fmt.Sprintf("k%d", msgN), Title: "message in " + conv, Summary: text,
		Conversation: bus.Conversation{Channel: "slack", ID: conv, Person: person}, At: at}.BusEvent("a")
	if e.ID == "" {
		e.ID = fmt.Sprintf("ev-%d", msgN)
	}
	return e
}

// A record of sends that cannot be read is not one with nothing in it.
func TestAnUnreadableRecordIsNotNothingSent(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	l := r.a.laneSet()
	b := &turnBatch{id: "unread", events: []*waiting{{evt: says(operatorChat, "a")}}, started: time.Now()}
	cause := &turnFailure{err: errors.New("down")}
	if did, acted := l.whatItDid(b, b.started, nil, cause); acted || did.Unread {
		t.Fatalf("readable: acted %v, %+v", acted, did)
	}
	if _, err := r.st.DB().Exec(`ALTER TABLE channel_messages RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	did, acted := l.whatItDid(b, b.started, nil, cause)
	if !acted || !did.Unread {
		t.Fatalf("unreadable: acted %v, %+v", acted, did)
	}
	if _, known := r.a.doneBy(turnInput{}, b.started, cause); known {
		t.Error("what was done is said to be known")
	}
	b.before = []*turnDid{did}
	if note := beforeNote(b); !strings.Contains(note, "could not be read") {
		t.Errorf("the next turn is told:\n%s", note)
	}
	for _, text := range []string{
		l.actedText(turnInput{events: b.evts(), unsure: true}, b.started, did, cause),
		turnFailedNotice("down", nil, true, 1),
	} {
		if strings.Contains(text, "on record as sent") || strings.Contains(text, "Nothing was done") || !strings.Contains(text, "can't tell") {
			t.Errorf("the notice:\n%s", text)
		}
	}
}

// Setting one computer's clock takes no hold from anybody: holds go by the
// database's time.
func TestAClockThatJumpsGivesNobodyASecondTurn(t *testing.T) {
	db := newFakeClock()
	r := laneAgent(t, "1ns", func(a *Agent) { a.laneDeps.leaseTime = func() (time.Time, error) { return db.Now(), nil } })
	release := r.session.hold()
	r.send(says(operatorChat, "one question"))
	r.waitTurns(1)
	first := r.alongside(laneHolder{process: "other", host: thisProcess.host, pid: os.Getppid()})
	r.clock.setTo(5 * time.Minute)
	r.clock.advance(laneRetry)
	if waitFor(200*time.Millisecond, func() bool { return len(r.session.turns()) > 0 }) {
		t.Fatal("the second process ran it too")
	}
	release()
	eventually(t, "it is answered", func() bool { return len(r.chats.all()) == 1 })
	first.waitIdle()
}

// A process that slept wakes in the middle of a turn whose work another has
// taken: nothing of that turn goes out any more, and it closes nothing.
func TestAfterAPauseOnlyOneProcessActs(t *testing.T) {
	db := newFakeClock()
	r := laneAgent(t, "1ns", func(a *Agent) { a.laneDeps.leaseTime = func() (time.Time, error) { return db.Now(), nil } })
	release := r.session.hold()
	r.send(says(operatorChat, "one question"))
	r.waitTurns(1)
	first := r.alongside(laneHolder{process: "other", host: thisProcess.host, pid: os.Getppid()})
	act, look := &lookTool{name: "do.it"}, &lookTool{name: "look.up", readOnly: true}
	run := func(tool tools.Tool) bool {
		res, err := first.a.executeRecorded(context.Background(), tool, nil)
		return err == nil && !res.IsError
	}
	if !run(act) {
		t.Fatal("refused while it holds the lanes")
	}
	db.setTo(5 * time.Minute)
	// Whoever is next takes the hold, before the first has noticed.
	second := r.a.laneSet()
	second.load(false)
	r.waitTurns(1)
	if run(act) {
		t.Error("a tool that acts ran in the process that lost its hold")
	}
	if !run(look) {
		t.Error("a tool that only reads was refused")
	}
	release()
	// Both processes write at once here, so a close may meet "database is
	// locked"; it is owed and made again after laneRetry, on the rig's clock.
	eventually(t, "the turn closed", func() bool {
		second.mu.Lock()
		owed, quiet := len(second.owed), len(second.known) == 0 && !second.busy
		second.mu.Unlock()
		if owed > 0 {
			r.clock.advance(laneRetry)
		}
		return quiet
	})
	r.waitIdle()
	time.Sleep(50 * time.Millisecond)
	if got := r.chats.all(); len(got) != 1 {
		t.Errorf("answers %q", got)
	}
}

// Two people in one group of the operator's: with a burst from both, no turn
// has the words of both, and each message is in one turn at most.
func TestTwoSendersInOneGroupShareNoTurn(t *testing.T) {
	for _, mode := range []identity.Mode{identity.ModeOff, identity.ModeOn} {
		t.Run(string(mode), func(t *testing.T) {
			r := laneAgent(t, "1s", func(a *Agent) {
				a.SetOperatorChats([]string{opNumber, listedGroup})
				p, err := identity.NewPeople(mode, identity.New("", []string{opNumber}), a.store, zap.NewNop())
				if err != nil {
					t.Fatal(err)
				}
				a.SetPeople(p)
			})
			r.send(inGroup(listedGroup, opNumber, "alpha"), inGroup(listedGroup, colleagueNumber, "bravo"),
				inGroup(listedGroup, opNumber, "charlie"), inGroup(listedGroup, colleagueNumber, "delta"))
			eventually(t, "done", func() bool {
				r.clock.advance(time.Second)
				evs, bs, err := r.st.OpenLanes("a")
				return err == nil && len(evs)+len(bs) == 0
			})
			r.waitIdle()
			count := map[string]int{}
			for _, p := range r.session.turns() {
				_, p, _ = strings.Cut(p, "## Current Task")
				mine := strings.Contains(p, "alpha") || strings.Contains(p, "charlie")
				theirs := strings.Contains(p, "bravo") || strings.Contains(p, "delta")
				if mine && theirs {
					t.Errorf("one turn has both:\n%s", p)
				}
				for _, w := range []string{"alpha", "bravo", "charlie", "delta"} {
					if strings.Contains(p, w) {
						count[w]++
					}
				}
			}
			want := 0 // on, a colleague's is for the loops
			if mode == identity.ModeOff {
				want = 1
			}
			if count["alpha"] != 1 || count["charlie"] != 1 || count["bravo"] != want || count["delta"] != want {
				t.Errorf("turns with each: %v", count)
			}
		})
	}
}
