package agent

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// A turn that fails: what it did is not done again, and when it is the model
// that is out, nothing is lost and little is said.

// heard is what the operator was told, by any route.
type heard struct {
	mu   sync.Mutex
	said []string
}

func (h *heard) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.said...)
}

// listen has every notice and report land in h.
func (h *heard) listen(a *Agent) {
	add := func(s string) error {
		if s == ackMessage {
			return nil
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.said = append(h.said, s)
		return nil
	}
	a.SetStatusSend(func(_, _, s string) error { return add(s) })
	a.SetOperatorReport(add)
}

func (r *laneRig) recovered() { r.failOn("no turn holds this") }

// rebootStopped is the process ending as it should, and the next one starting.
func (r *laneRig) rebootStopped() {
	r.t.Helper()
	if err := r.a.Stop(); err != nil {
		r.t.Fatal(err)
	}
	r.a.laneSet().wait(5 * time.Second)
	r.reboot()
}

// waitOut waits until the model is known to be down, or up again.
func (r *laneRig) waitOut(down bool) {
	r.t.Helper()
	l := r.a.laneSet()
	eventually(r.t, fmt.Sprintf("outage: %v", down), func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return (l.out != nil) == down && !l.busy
	})
}

func (r *laneRig) ledger(chat string) []string {
	r.t.Helper()
	var out []string
	for _, s := range r.chats.all() {
		if strings.HasPrefix(s, chat+": ") {
			out = append(out, s)
		}
	}
	return out
}

// Four messages shared a turn; on the fallback it sent, and then the model
// failed. Tried again in halves it sent four times, and each time said that
// nothing had been done.
func TestAFailedTurnThatSentIsNeverRunAgain(t *testing.T) {
	for name, calls := range map[string][]karmahelper.ToolCallRecord{
		"nothing but the record of sends knows": nil,
		"the failure says what ran":             {{Name: "comms.send", Input: map[string]any{"target": "a-client"}}},
	} {
		t.Run(name, func(t *testing.T) {
			var h heard
			r := laneAgent(t, "1ns", h.listen)
			r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
				if !strings.Contains(p, "part 0") || strings.Contains(p, "is it done") {
					return "It went out once.", nil, nil
				}
				_ = r.a.commsSend("wa", "a-client", fmt.Sprintf("the invoice (%d)", len(r.ledger("a-client"))+1))
				return "", calls, errors.New("all models failed")
			}}))
			release := r.busyWith()
			var evs []bus.Event
			for i := range 4 {
				evs = append(evs, says(operatorChat, fmt.Sprintf("send the client the invoice, part %d", i)))
			}
			r.send(evs...)
			r.waitScreened(4)
			r.failOn("send the client")
			release()
			eventually(t, "all four closed", func() bool { return r.statuses(evs)[store.TurnFailed] == 4 })
			r.waitIdle()
			if got := r.ledger("a-client"); len(got) != 1 {
				t.Fatalf("the client got %q", got)
			}
			said := h.all()
			if len(said) != 1 || !strings.Contains(said[0], "the invoice (1)") || strings.Contains(said[0], "Nothing was done") ||
				!strings.Contains(said[0], "those 4 messages") {
				t.Fatalf("the operator was told %q", said)
			}
			// What comes next in the chat is handled knowing what went out.
			var asked string
			r.session.mu.Lock()
			r.session.during = func(p string) { asked = p }
			r.session.mu.Unlock()
			r.recovered()
			r.send(says(operatorChat, "is it done"))
			r.waitIdle()
			if !inOrder(asked, "failed part-way", "part 0", "Do not send these again", "the invoice (1)", "## Current Task", "is it done") {
				t.Fatalf("the next turn is asked:\n%s", asked)
			}
			// And until it is closed: the turn after that has nothing to know.
			r.closeAllOpen()
			r.send(says(operatorChat, "thank you"))
			r.waitIdle()
			if strings.Contains(asked, "failed part-way") {
				t.Fatalf("told again:\n%s", asked)
			}
		})
	}
}

// One half works, the other sends something and fails: the half still waiting
// is run once, and knows.
func TestTheOtherHalfKnowsWhatTheFirstDid(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		if p := own(p); strings.Contains(p, "part 0") && !strings.Contains(p, "part 3") {
			_ = r.a.commsSend("wa", "a-client", "the first half")
		}
		return "", nil, errors.New("cannot take this")
	}}))
	release := r.busyWith()
	for i := range 4 {
		r.send(says(operatorChat, fmt.Sprintf("part %d", i)))
	}
	r.waitScreened(4)
	r.failOn("\"part 0\"") // as the message, not as what the note says of it
	release()
	r.waitIdle()
	got := r.session.turns()
	if len(got) != 4 { // the one before, the shared one, and a half each
		t.Fatalf("%d turns", len(got))
	}
	if last := got[3]; !inOrder(last, "failed part-way", "the first half", "part 2", "part 3") || strings.Contains(last, "\"part 0\"") {
		t.Fatalf("the second half is asked:\n%s", last)
	}
}

// What a failed turn did outlives a restart.
func TestWhatAFailedTurnDidOutlivesARestart(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	r.session.during = func(string) { r.a.RecordSend("wa", "someone", "", "the figures")(true) }
	r.failOn("send the figures")
	r.send(says(operatorChat, "send the figures"))
	r.waitIdle()
	r.rebootStopped()
	r.send(says(operatorChat, "did they go"))
	r.waitIdle()
	got := r.session.turns()
	if last := got[len(got)-1]; !inOrder(last, "failed part-way", "the figures", "did they go") {
		t.Fatalf("asked:\n%s", last)
	}
}

// Nothing works while a burst comes in: the messages wait, the operator hears
// of it once and once more when it is over, and every message is answered.
func TestMessagesWaitWhileTheModelIsDown(t *testing.T) {
	for _, c := range []struct{ n, words int }{{12, 1}, {300, 1}, {300, 300}} {
		t.Run(fmt.Sprintf("%d of %d words", c.n, c.words), func(t *testing.T) {
			var h heard
			r := laneAgent(t, "1ns", h.listen)
			release := r.busyWith()
			var evs []bus.Event
			for i := range c.n {
				evs = append(evs, says(operatorChat, fmt.Sprintf("part%03d. ", i)+strings.Repeat("words ", c.words)))
			}
			r.send(evs...)
			other := posted("room", "from elsewhere")
			r.send(other)
			evs = append(evs, other)
			r.waitScreened(c.n + 1)
			r.failOn("")
			release()
			r.waitOut(true)
			r.waitScreened(c.n + 1)
			turns := len(r.session.turns())
			for range 20 { // twenty minutes of it
				r.askedAgain()
			}
			late := says(operatorChat, "are you there")
			r.send(late)
			evs = append(evs, late)
			r.waitScreened(c.n + 2)
			if n := len(r.session.turns()); n != turns {
				t.Fatalf("%d turns were tried while the model was down", n-turns)
			}
			if got := r.statuses(evs); got[store.TurnFailed] != 0 {
				t.Fatalf("closed as failed: %v", got)
			}
			said := h.all()
			if len(said) != 1 || !strings.Contains(said[0], fmt.Sprintf("%d messages are waiting: %d from you, 1 from ", c.n+1, c.n)) {
				t.Fatalf("told %q", said)
			}
			r.a.mu.RLock()
			restarts, streak := r.a.restarts, r.a.errorStreak
			r.a.mu.RUnlock()
			if restarts != 0 || streak != 0 {
				t.Errorf("%d restarts, streak %d", restarts, streak)
			}

			r.recovered()
			r.askedAgain()
			r.waitIdle()
			if got := r.statuses(evs); got[store.TurnOK] != len(evs) {
				t.Fatalf("after it is back: %v", got)
			}
			after := strings.Join(r.session.turns()[turns:], "\n")
			for i := range c.n {
				if w := fmt.Sprintf("part%03d.", i); !strings.Contains(after, w) {
					t.Fatalf("%s was never handled", w)
				}
			}
			said = h.all()
			if len(said) != 2 || !strings.Contains(said[1], fmt.Sprintf("%d messages are waiting: %d from you, 1 from ", c.n+2, c.n+1)) {
				t.Fatalf("told %q", said)
			}
		})
	}
}

// askedAgain lets time pass until the model has been asked once more.
func (r *laneRig) askedAgain() {
	r.t.Helper()
	before := r.probes()
	eventually(r.t, "it asks again", func() bool {
		r.clock.advance(time.Minute)
		return r.probes() > before
	})
}

func (r *laneRig) probes() int {
	r.session.mu.Lock()
	defer r.session.mu.Unlock()
	return r.session.probes
}

// An outage goes on through a restart, without a second word about it.
func TestAnOutageOutlivesARestart(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	r.failOn("")
	e := says(operatorChat, "hello")
	r.send(e)
	r.waitOut(true)
	eventually(t, "it is told", func() bool { return len(h.all()) == 1 })
	r.rebootStopped()
	r.failOn("")
	r.waitOut(true)
	turns := len(r.session.turns())
	r.askedAgain()
	if n := len(r.session.turns()); n != turns {
		t.Fatalf("%d turns were tried", n-turns)
	}
	r.recovered()
	r.askedAgain()
	r.waitIdle()
	if got := r.statuses([]bus.Event{e}); got[store.TurnOK] != 1 {
		t.Fatalf("%v", got)
	}
	if said := h.all(); len(said) != 2 {
		t.Fatalf("told %q", said)
	}
}

// A notice that cannot go out is said when it can, once.
func TestAnOutageIsToldWhenItCanBe(t *testing.T) {
	var h heard
	var broken sync.Mutex
	refuse := true
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		say := a.statusSend
		a.SetStatusSend(func(c, to, s string) error {
			broken.Lock()
			defer broken.Unlock()
			if refuse {
				return errors.New("the bridge is down too")
			}
			return say(c, to, s)
		})
	})
	r.failOn("")
	r.send(says(operatorChat, "hello"))
	r.waitOut(true)
	broken.Lock()
	refuse = false
	broken.Unlock()
	for range 3 {
		r.askedAgain()
	}
	if said := h.all(); len(said) != 1 {
		t.Fatalf("told %q", said)
	}
}

// Several messages no turn can take, side by side among good ones, fail
// alone; the good ones are all handled.
func TestOnlyTheBadOnesFail(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	release := r.busyWith()
	var good, bad []bus.Event
	for i := range 40 {
		if i >= 3 && i < 9 {
			bad = append(bad, says(operatorChat, fmt.Sprintf("BAD %d", i)))
			r.send(bad[len(bad)-1])
			continue
		}
		good = append(good, says(operatorChat, fmt.Sprintf("part %d", i)))
		r.send(good[len(good)-1])
	}
	r.waitScreened(40)
	r.failOn("BAD")
	release()
	eventually(t, "all are over", func() bool {
		r.clock.advance(time.Minute)
		return r.statuses(good)[store.TurnOK] == len(good) && r.statuses(bad)[store.TurnFailed] == len(bad)
	})
	r.waitIdle()
	if n := len(h.all()); n > laneLoneFails+2 {
		t.Fatalf("%d notices: %q", n, h.all())
	}
	if last := h.all()[len(h.all())-1]; !strings.Contains(last, "could not handle 3 of them") || !strings.Contains(last, "BAD 8") {
		t.Fatalf("at the end it says %q", last)
	}
}

// Turn after turn fails though the model answers: they go on, a while apart,
// and one thing is said, not one each.
func TestTurnsThatAllFailAreTriedSlowly(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	r.failOn("part")
	var evs []bus.Event
	for i := range 6 {
		evs = append(evs, says(operatorChat, fmt.Sprintf("part %d", i)))
	}
	r.send(evs[0])
	eventually(t, "one fails", func() bool { return r.statuses(evs[:1])[store.TurnFailed] == 1 })
	r.send(evs[1])
	eventually(t, "two fail", func() bool { return r.statuses(evs[:2])[store.TurnFailed] == 2 })
	r.send(evs[2])
	eventually(t, "three fail", func() bool { return r.statuses(evs[:3])[store.TurnFailed] == 3 })
	r.waitOut(true)
	said := len(h.all())
	r.send(evs[3:]...)
	r.waitScreened(3)
	turns := len(r.session.turns())
	r.clock.advance(laneProbeFirst)
	eventually(t, "one turn is let through", func() bool { return len(r.session.turns()) == turns+1 })
	time.Sleep(30 * time.Millisecond)
	if n := len(r.session.turns()); n != turns+1 {
		t.Fatalf("%d turns at once", n-turns)
	}
	r.recovered()
	r.askedAgain()
	r.waitIdle()
	if got := r.statuses(evs[3:]); got[store.TurnOK] != 3 {
		t.Fatalf("%v", got)
	}
	if n := len(h.all()); n != said+1 {
		t.Fatalf("told %q", h.all())
	}
}

// Two disks' worth of trouble: the database refuses while the model is down.
func TestAnOutageOnAFullDiskLosesNothing(t *testing.T) {
	var d *fullDisk
	r := laneAgent(t, "1ns", func(a *Agent) {
		d = &fullDisk{laneStore: a.store}
		a.laneDeps.store = d
	})
	r.failOn("")
	d.full.Store(true)
	e := []bus.Event{says(operatorChat, "one"), says(operatorChat, "two")}
	r.send(e...)
	r.waitOut(true)
	d.full.Store(false)
	r.recovered()
	r.askedAgain()
	r.waitIdle()
	if got := r.statuses(e); got[store.TurnOK] != 2 {
		t.Fatalf("%v", got)
	}
}

// noSends is a store that cannot say what a turn sent.
type noSends struct{ laneStore }

func (noSends) TurnSends(string) ([]store.TurnSend, error) { return nil, errors.New("disk I/O error") }

// Without the record nobody knows what a failed turn did: it is not run again,
// and the notice does not say that nothing was done.
func TestAFailedTurnNobodyCanVouchForSaysSo(t *testing.T) {
	var h heard
	r := laneAgent(t, "", h.listen)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KARMAX_COALESCE", "1ns")
	r.a.laneDeps.store = noSends{r.st}
	r.restart()
	r.failOn("hello")
	e := says(operatorChat, "hello")
	r.send(e)
	eventually(t, "it is closed", func() bool { return r.statuses([]bus.Event{e})[store.TurnFailed] == 1 })
	eventually(t, "it is told", func() bool { return len(h.all()) == 1 })
	if said := h.all()[0]; strings.Contains(said, "Nothing was done") || !strings.Contains(said, "can't tell") {
		t.Fatalf("told %q", said)
	}
	if n := len(r.session.turns()); n != 1 {
		t.Fatalf("%d turns", n)
	}
}

// Turns fail while the model answers, and then the model stops answering too:
// one outage, told once, and its end told once.
func TestAnOutageThatChangesItsCauseIsToldOnce(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	r.failOn("boom")
	var evs []bus.Event
	for i := range laneLoneFails + 2 {
		e := posted(fmt.Sprintf("room%d", i), fmt.Sprintf("boom %d", i))
		evs = append(evs, e)
		r.send(e)
	}
	r.waitOut(true)
	eventually(t, "it is told", func() bool { return len(h.all()) == 1 })

	// The next probe answers, so a turn is tried; it fails, and the probe it
	// makes then does not answer: now it is the model.
	probes := 0
	r.session.mu.Lock()
	r.session.fail = func(p string) error {
		if p != laneProbePrompt {
			return errors.New("cannot take this")
		}
		probes++
		if probes == 1 {
			return nil
		}
		return errors.New("model unavailable")
	}
	r.session.mu.Unlock()
	late := posted("room-late", "boom late")
	r.send(late)
	for range 5 {
		r.askedAgain()
	}
	r.waitOut(true)
	if got := h.all(); len(got) != 1 {
		t.Fatalf("one outage was told as %d: %q", len(got), got)
	}
	r.recovered()
	r.askedAgain()
	r.waitOut(false)
	eventually(t, "its end is told", func() bool { return len(h.all()) == 2 })
	if got := h.all(); !strings.Contains(got[1], "works again") {
		t.Fatalf("told %q", got)
	}
}

// The end of an outage nobody was told of is not told either; and of what
// failed in it, ten are named.
func TestTheEndOfAnOutageIsToldOnlyWhenItsStartWas(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	l := r.a.laneSet()
	failed := make([]string, 300)
	for i := range failed {
		failed[i] = fmt.Sprintf("failed thing %03d", i)
	}
	l.mu.Lock()
	l.out = &outage{Since: r.clock.Now(), Why: "model unavailable", Failed: failed}
	l.mu.Unlock()
	l.back()
	if got := h.all(); len(got) != 0 {
		t.Fatalf("an outage never told was told over: %q", got)
	}
	l.mu.Lock()
	l.out = &outage{Since: r.clock.Now(), Why: "model unavailable", Told: true, Failed: failed}
	l.mu.Unlock()
	l.back()
	got := h.all()
	if len(got) != 1 || !strings.Contains(got[0], "300 of them") || strings.Count(got[0], "failed thing") != 10 {
		t.Fatalf("told %q", got)
	}
}

// An outage that ended is over for the next process too.
func TestAnOutageThatEndedStaysEnded(t *testing.T) {
	var h heard
	r := laneAgent(t, "1ns", h.listen)
	r.failOn("")
	r.send(says(operatorChat, "hello"))
	r.waitOut(true)
	r.recovered()
	r.askedAgain()
	r.waitOut(false)
	r.waitIdle()
	r.rebootStopped()
	l := r.a.laneSet()
	l.mu.Lock()
	out := l.out
	l.mu.Unlock()
	if out != nil {
		t.Fatalf("the next process thinks the model is down: %+v", out)
	}
}

// What waits is counted by chat: the six with most by name, the rest together.
func TestWhatWaitsNamesSixChatsAndCountsTheRest(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	var ws []*waiting
	for i := range 9 {
		for range 9 - i {
			e := says(fmt.Sprintf("room%d", i), "hello")
			e.Payload["sender_name"] = fmt.Sprintf("Person %d", i)
			ws = append(ws, &waiting{id: e.ID, evt: e})
		}
	}
	got := r.a.whatWaits(ws)
	if !strings.Contains(got, "45 messages are waiting") || !strings.Contains(got, "6 from 3 other places") || strings.Contains(got, "Person 6") {
		t.Fatalf("%s", got)
	}
}
