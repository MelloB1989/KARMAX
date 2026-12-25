package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// mortal is a process that can die: from then on its goroutines stop where
// they are, and nothing it does reaches the disk or anybody.
type mortal struct {
	laneStore
	dead atomic.Bool
	mu   sync.Mutex
	step string
	skip int
}

func (m *mortal) park() {
	if m.dead.Load() {
		select {}
	}
}

// at dies the skip+1th time the armed step is reached.
func (m *mortal) at(step string) {
	m.park()
	m.mu.Lock()
	hit := m.step == step
	if hit && m.skip > 0 {
		m.skip--
		hit = false
	}
	m.mu.Unlock()
	if hit {
		m.dead.Store(true)
		m.park()
	}
}

func (m *mortal) arm(step string, skip int) {
	m.mu.Lock()
	m.step, m.skip = step, skip
	m.mu.Unlock()
}

func (m *mortal) AddLaneEvent(e store.LaneEvent) (string, error) {
	m.park()
	return m.laneStore.AddLaneEvent(e)
}
func (m *mortal) SetLaneEventScreened(a, b, c string, at time.Time) error {
	m.park()
	return m.laneStore.SetLaneEventScreened(a, b, c, at)
}
func (m *mortal) CloseLaneEvent(a, b, c string) error {
	m.park()
	return m.laneStore.CloseLaneEvent(a, b, c)
}
func (m *mortal) StartTurnBatch(b store.TurnBatch) error {
	m.park()
	return m.laneStore.StartTurnBatch(b)
}
func (m *mortal) FinishTurnBatch(a, b, c string) error {
	m.park()
	return m.laneStore.FinishTurnBatch(a, b, c)
}
func (m *mortal) BeginTurnSend(s store.TurnSend) error { m.park(); return m.laneStore.BeginTurnSend(s) }
func (m *mortal) EndTurnSend(id string, sent bool) error {
	m.park()
	return m.laneStore.EndTurnSend(id, sent)
}

// mortalAgent is laneAgent whose process can be killed, and booted again.
func mortalAgent(t *testing.T, coalesce string) (*laneRig, func() *mortal) {
	var m atomic.Pointer[mortal]
	r := laneAgent(t, coalesce, func(a *Agent) {
		mine := &mortal{laneStore: a.store}
		m.Store(mine)
		a.laneDeps.store, a.laneDeps.step = mine, mine.at
		send := a.commsSend
		a.SetCommsSend(func(channel, target, content string) error {
			mine.park()
			return send(channel, target, content)
		})
	})
	return r, m.Load
}

// killSession lets the dead process's turn go nowhere, and gives the next one
// a session of its own.
func (r *laneRig) reboot() {
	r.t.Helper()
	old := r.session
	r.session = &session{reply: old.reply}
	r.boot()
}

func TestAProcessKilledAtAnyStepLosesNothingAndAnswersOnce(t *testing.T) {
	words := []string{"alpha", "bravo", "charlie"}
	answer := func(prompt string) string {
		prompt = own(prompt)
		var said []string
		for _, w := range words {
			if strings.Contains(prompt, w) {
				said = append(said, w)
			}
		}
		return "about " + strings.Join(said, " and ")
	}
	steps := []struct {
		name string
		skip int
		// early: it falls while the last message is being taken in.
		early bool
		// unknown: whether the answer went cannot be known, so it is not sent
		// again, and the operator is told in their app.
		unknown bool
	}{
		{name: "accepted", early: true}, {name: "screened", early: true}, {name: "screened-saved", early: true},
		{name: "claimed"}, {name: "in the turn"}, {name: "send-recorded", unknown: true}, {name: "send-made"}, {name: "send-closed"},
		{name: "turn-over", skip: 1}, {name: "finished", skip: 1},
	}
	for _, coalesce := range []string{"1ns", "5s"} {
		for _, s := range steps {
			t.Run(coalesce+" "+s.name, func(t *testing.T) {
				r, proc := mortalAgent(t, coalesce)
				r.session.reply = answer
				var release func()
				if coalesce == "1ns" {
					release = r.busyWith()
				} else {
					release = r.session.hold()
					r.send(alarm("cpu", false))
					r.waitTurns(1)
				}
				var evs []bus.Event
				for _, w := range words {
					evs = append(evs, says(operatorChat, w))
				}
				r.send(evs[0], evs[1])
				r.waitScreened(2)
				m := proc()
				if s.early {
					m.arm(s.name, 0)
				}
				told := make(chan error, 1)
				go func() { told <- r.a.Send(evs[2]) }()
				if !s.early {
					if err := <-told; err != nil {
						t.Fatal(err)
					}
					r.waitScreened(3)
					m.arm(s.name, s.skip)
					if s.name == "in the turn" {
						r.session.mu.Lock()
						r.session.during = func(string) { m.at("in the turn") }
						r.session.mu.Unlock()
					}
					release()
				}
				eventually(t, "it died", m.dead.Load)

				r.reboot()
				// The bus had no answer for a message it was still handing over,
				// so it hands it over again; the others it may.
				for _, e := range evs {
					if err := r.a.Send(e); err != nil {
						t.Fatal(err)
					}
				}
				r.waitIdle()
				got := r.chats.all()
				notes, _ := r.st.ListNotifications(10)
				for _, w := range words {
					n := 0
					for _, c := range got {
						n += strings.Count(c, w)
					}
					if s.unknown {
						for _, x := range notes {
							n += strings.Count(x.Body, w)
						}
					}
					if n != 1 {
						t.Errorf("%s was answered %d times: %q", w, n, got)
					}
				}
				if s.unknown && (len(got) != 1 || !strings.Contains(got[0], "can't tell whether my answer reached you")) {
					t.Errorf("sent again, or not said: %q", got)
				}
				for _, x := range notes {
					if !s.unknown && x.Kind != "report" {
						t.Errorf("nothing was in doubt, and the app says %q", x.Body)
					}
				}
				for _, e := range evs {
					if st, err := r.st.AddLaneEvent(store.LaneEvent{EventID: e.ID, AgentID: "a"}); err != nil || st != store.LaneClosed {
						t.Errorf("%s is %s %v after its turn", e.ID, st, err)
					}
				}
			})
		}
	}
}

// The same second, across a crash: the answer to the message before is not
// this one's.
func TestAfterACrashTheLastTurnsAnswerIsNotTakenForThisOnes(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	startOfASecond()
	r.send(says(operatorChat, "the first question"))
	eventually(t, "the first answer", func() bool { return len(r.chats.all()) == 1 })
	m := proc()
	r.session.mu.Lock()
	r.session.during = func(string) { m.dead.Store(true); m.park() }
	r.session.mu.Unlock()
	r.send(says(operatorChat, "the second question"))
	eventually(t, "it died", m.dead.Load)
	r.reboot()
	r.waitIdle()
	if got := r.chats.all(); len(got) != 2 {
		notes, _ := r.st.ListNotifications(5)
		t.Fatalf("answers: %q, told in the app: %+v", got, notes)
	}
}

// Delivered, and the process died before anything recorded it: not even the
// outbound record knows.
func TestASendNobodyRecordedIsNotRepeated(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	m := proc()
	r.a.SetCommsSend(func(_, target, content string) error {
		r.chats.mu.Lock()
		r.chats.sent = append(r.chats.sent, target+": "+content)
		r.chats.mu.Unlock()
		m.dead.Store(true)
		m.park()
		return nil
	})
	r.send(says(operatorChat, "one question"))
	eventually(t, "it died", m.dead.Load)
	r.reboot()
	r.waitIdle()
	if got := r.chats.all(); len(got) != 2 || strings.Contains(got[1], "quarter past four") || !strings.Contains(got[1], "can't tell whether") {
		t.Fatalf("sent %q", got)
	}
	if got := r.session.turns(); len(got) != 1 || !strings.Contains(got[0], "May or may not have been sent") {
		t.Fatalf("the second run was not told: %q", got)
	}
}

// What a turn did for somebody else before it died is shown to its next run.
func TestTheNextRunIsToldWhatTheFirstSent(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	m := proc()
	r.session.during = func(string) {
		done := r.a.RecordSend("wa", "someone-else", "", "the figures you wanted")
		done(true)
		if id, evs := r.a.CurrentBatch(); id == "" || len(evs) != 1 {
			t.Errorf("current batch %q %v", id, evs)
		}
		m.dead.Store(true)
		m.park()
	}
	r.send(says(operatorChat, "send them the figures"))
	eventually(t, "it died", m.dead.Load)
	r.reboot()
	r.waitIdle()
	if got := r.session.turns(); len(got) != 1 || !inOrder(got[0], "Already sent", "the figures you wanted") {
		t.Fatalf("the second run: %q", got)
	}
	if got := r.chats.all(); len(got) != 1 {
		t.Fatalf("answers %q", got)
	}
}

// An event that kills the process takes nobody else with it.
func TestAnEventThatKeepsKillingTheProcessIsGivenUpAlone(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	deadly := func() {
		m := proc()
		r.session.mu.Lock()
		r.session.during = func(p string) {
			if strings.Contains(p, "POISON") {
				m.dead.Store(true)
			}
			m.park()
		}
		r.session.mu.Unlock()
	}
	release := r.busyWith()
	good, bad := posted("room", "a fair question"), posted("room", "POISON")
	r.send(good, bad)
	r.waitScreened(2)
	deadly()
	release()
	var served atomic.Int32
	for range 4 {
		if !waitFor(5*time.Second, func() bool { return proc().dead.Load() }) {
			break
		}
		r.session = &session{during: func(p string) {
			m := proc()
			if strings.Contains(p, "POISON") {
				m.dead.Store(true)
			}
			m.park()
			if strings.Contains(p, "a fair question") {
				served.Add(1)
			}
		}}
		r.boot()
	}
	r.waitIdle()
	if n := served.Load(); n != 1 {
		t.Fatalf("the good one was served %d times", n)
	}
	row, _, _ := r.st.AgentTurnByEvent(bad.ID)
	if row.Status != store.TurnDead {
		t.Fatalf("the bad one is %q", row.Status)
	}
}

// restart starts a stopped agent, as it does itself after errors.
func (r *laneRig) restart() {
	r.t.Helper()
	// Its models are off before its first turn reads them.
	r.a.laneDeps.step = func(step string) {
		if step == "claimed" {
			r.a.memoryModel, r.a.summaryModel = nil, nil
		}
	}
	if err := r.a.Start(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func waitFor(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

// Stopping and starting the agent inside the process is not a crash, but its
// turn is cut off all the same.
func TestARestartMidTurnRunsItOnceMore(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	r.session.hold()
	r.send(says(operatorChat, "carry on"))
	r.waitTurns(1)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.session.mu.Lock()
	r.session.gate = nil
	r.session.mu.Unlock()
	r.restart()
	r.waitTurns(2)
	r.waitIdle()
	if got := r.chats.all(); len(got) != 1 || len(r.session.turns()) != 2 {
		t.Fatalf("answers %q in %d turns", got, len(r.session.turns()))
	}
}

// The agent restarts itself when other turns keep failing. That is not the fault
// of the turn it cuts off, which is never given up for it; a stop the turn may
// have asked for itself counts, or it could ask forever.
func TestTheAgentsOwnRestartsAreNotHeldAgainstATurn(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(fmt.Sprint("its own ", own), func(t *testing.T) {
			r := laneAgent(t, "1ns", nil)
			release := r.session.hold()
			e := says(operatorChat, "a long piece of work")
			r.send(e)
			for n := range laneMaxStarts {
				r.waitTurns(n + 1)
				r.a.mu.Lock()
				r.a.restartPending = own
				r.a.mu.Unlock()
				if err := r.a.Stop(); err != nil {
					t.Fatal(err)
				}
				r.restart()
			}
			want := store.TurnDead
			if own {
				want = store.TurnOK
				r.waitTurns(laneMaxStarts + 1)
			}
			release()
			r.waitIdle()
			if row, _, _ := r.st.AgentTurnByEvent(e.ID); row.Status != want {
				t.Fatalf("after %d restarts it is %q, want %q", laneMaxStarts, row.Status, want)
			}
		})
	}
}

// A turn that takes its time to stop is waited for: starting beside it would
// run its events again while it still answers them.
func TestARestartWaitsForTheTurnThatIsEnding(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	ending := make(chan struct{})
	r.session.during = func(string) { <-ending }
	r.send(says(operatorChat, "nearly there"))
	r.waitTurns(1)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	go func() { r.restart(); close(started) }()
	select {
	case <-started:
		t.Error("it started while its last turn was still running")
	case <-time.After(300 * time.Millisecond):
	}
	close(ending)
	<-started
	r.waitIdle()
	if got := r.chats.all(); len(got) != 1 || len(r.session.turns()) != 1 {
		t.Fatalf("answers %q in %d turns", got, len(r.session.turns()))
	}
}

// With lanes switched off, what they had waiting goes to the recovery every
// other turn uses.
func TestSwitchingOffHandsBackWhatWaits(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	release := r.busyWith()
	defer release()
	e := says(operatorChat, "still here")
	r.send(e)
	r.waitScreened(1)
	proc().dead.Store(true)
	t.Setenv("KARMAX_COALESCE", "")
	r.reboot()
	time.Sleep(5 * time.Millisecond)
	stale, err := r.st.ReapStaleTurns(time.Now(), 3)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range stale {
		found = found || s.EventID == e.ID
	}
	if !found {
		t.Fatalf("the old recovery does not see it: %+v", stale)
	}
}

// fullDisk refuses writes while full.
type fullDisk struct {
	laneStore
	full, claims atomic.Bool
}

func (d *fullDisk) refuse() error {
	if d.full.Load() {
		return errors.New("database or disk is full")
	}
	return nil
}

func (d *fullDisk) AddLaneEvent(e store.LaneEvent) (string, error) {
	if err := d.refuse(); err != nil {
		return "", err
	}
	return d.laneStore.AddLaneEvent(e)
}
func (d *fullDisk) SetLaneEventScreened(a, b, c string, at time.Time) error {
	if err := d.refuse(); err != nil {
		return err
	}
	return d.laneStore.SetLaneEventScreened(a, b, c, at)
}
func (d *fullDisk) CloseLaneEvent(a, b, c string) error {
	if err := d.refuse(); err != nil {
		return err
	}
	return d.laneStore.CloseLaneEvent(a, b, c)
}
func (d *fullDisk) StartTurnBatch(b store.TurnBatch) error {
	if err := d.refuse(); err != nil {
		return err
	}
	return d.laneStore.StartTurnBatch(b)
}
func (d *fullDisk) FinishTurnBatch(a, b, c string) error {
	if err := d.refuse(); err != nil {
		return err
	}
	return d.laneStore.FinishTurnBatch(a, b, c)
}
func (d *fullDisk) SetLaneState(a, b, c string) error {
	if err := d.refuse(); err != nil {
		return err
	}
	return d.laneStore.SetLaneState(a, b, c)
}
func (d *fullDisk) BeginTurnSend(s store.TurnSend) error {
	if err := d.refuse(); err != nil {
		return err
	}
	return d.laneStore.BeginTurnSend(s)
}

func TestAFullDiskLosesNothingAndRepeatsNothing(t *testing.T) {
	for _, from := range []string{"arrival", "claim", "finish"} {
		t.Run(from, func(t *testing.T) {
			var d *fullDisk
			r := laneAgent(t, "1ns", func(a *Agent) {
				d = &fullDisk{laneStore: a.store}
				a.laneDeps.store = d
			})
			release := r.busyWith()
			d.full.Store(from == "arrival")
			evs := []bus.Event{says(operatorChat, "uno"), says(operatorChat, "dos")}
			r.send(evs...)
			r.waitScreened(2)
			d.full.Store(from != "finish")
			if from == "finish" {
				r.session.mu.Lock()
				r.session.during = func(string) { d.full.Store(true) }
				r.session.mu.Unlock()
			}
			release()
			eventually(t, "an answer", func() bool { return len(r.chats.all()) == 1 })
			for _, e := range evs { // again, while the disk is still full
				if err := r.a.Send(e); err != nil {
					t.Fatal(err)
				}
			}
			d.full.Store(false)
			l := r.a.laneSet()
			eventually(t, "every write is made", func() bool {
				r.clock.advance(laneRetry)
				l.mu.Lock()
				defer l.mu.Unlock()
				return len(l.owed) == 0 && len(l.known) == 0
			})
			r.waitIdle()
			if got := r.chats.all(); len(got) != 1 || len(r.session.turns()) != 2 {
				t.Fatalf("answers %q in %d turns", got, len(r.session.turns()))
			}
			for _, e := range evs {
				if st, err := r.st.AddLaneEvent(store.LaneEvent{EventID: e.ID, AgentID: "a"}); err != nil || st != store.LaneClosed {
					t.Errorf("%s: %s %v", e.ID, st, err)
				}
			}
		})
	}
}

// The agent restarts itself after errors, minutes later when they keep coming.
// The bus gives up on an event within seconds.
func TestWhatArrivesWhileTheAgentIsStoppedRunsWhenItStarts(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.send(says(operatorChat, "while you were out"))
	r.restart()
	r.waitTurns(1)
	r.waitIdle()
	if got := r.chats.all(); len(got) != 1 {
		t.Fatalf("answers %q", got)
	}
}

// After a crash, what was left waits for the agent's own engine rather than
// being answered by the fallback, but not for ever.
func TestWhatIsLeftWaitsForTheEngine(t *testing.T) {
	r, proc := mortalAgent(t, "1ns")
	r.session.hold()
	r.send(says(operatorChat, "before the crash"))
	r.waitTurns(1)
	proc().dead.Store(true)

	r.session = &session{}
	r.noEngine = true
	r.boot()
	l := r.a.laneSet()
	time.Sleep(30 * time.Millisecond)
	l.mu.Lock()
	busy := l.busy
	l.mu.Unlock()
	if busy {
		t.Fatal("it ran before the engine was there")
	}
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", nil))
	r.waitTurns(1)
	r.waitIdle()
}

// So does what was parked: taken back early, it was answered by the fallback,
// and where that has no key the model was held to be down and all news waited.
func TestWhatIsParkedWaitsForTheEngine(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "2")
	open := make(chan struct{})
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(func(ctx context.Context, e bus.Event) (bus.Event, bool) {
			select {
			case <-open:
			case <-ctx.Done():
			}
			return e, true
		})
	})
	for n := 1; n <= 12; n++ {
		r.send(posted("room", fmt.Sprintf("item %d.", n)))
	}
	eventually(t, "news is parked", func() bool { return r.parked() >= 8 })
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.a.laneSet().wait(5 * time.Second)
	parked := r.parked()
	if parked < 8 {
		t.Fatalf("%d are parked after the stop", parked)
	}
	close(open)

	r.session = &session{}
	r.noEngine = true
	r.boot()
	l := r.a.laneSet()
	time.Sleep(50 * time.Millisecond)
	l.mu.Lock()
	busy, out := l.busy, l.out
	l.mu.Unlock()
	if now := r.parked(); now != parked || busy || out != nil {
		t.Fatalf("before the engine was there: %d of %d still parked, a turn ran: %v, the model held down: %v", now, parked, busy, out != nil)
	}
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", nil))
	r.waitTurns(1)
	r.waitIdle()
}
