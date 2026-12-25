package agent

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// Two processes on one database would both work what waits in it. One does.

// deadPID is the id of a process that has ended.
func deadPID(t *testing.T) int {
	t.Helper()
	c := exec.Command("true")
	if err := c.Run(); err != nil {
		t.Skip("no process to have ended")
	}
	return c.Process.Pid
}

// alongside starts a second process on the rig's database while the first
// still runs, and returns the first.
func (r *laneRig) alongside(who laneHolder) (first laneRig) {
	first = *r
	prepare := r.prepare
	r.prepare = func(a *Agent) {
		if prepare != nil {
			prepare(a)
		}
		a.laneDeps.holder = &who
	}
	r.reboot()
	return first
}

func TestASecondProcessWaitsForTheFirst(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.session.hold()
	r.send(says(operatorChat, "one question"))
	r.waitTurns(1)
	first := r.alongside(laneHolder{process: "other", host: "elsewhere", pid: 1})
	mine := says(operatorChat, "and another")
	r.send(mine)
	for range 5 { // the first is alive, however long it takes
		r.clock.advance(time.Minute)
		time.Sleep(5 * time.Millisecond)
	}
	if got := r.session.turns(); len(got) != 0 {
		t.Fatalf("the second process ran %d turns beside the first", len(got))
	}
	release()
	eventually(t, "the first answers", func() bool { return len(r.chats.all()) == 1 })
	if err := first.a.Stop(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second takes over", func() bool {
		r.clock.advance(laneRetry)
		return r.statuses([]bus.Event{mine})[store.TurnOK] == 1
	})
	r.waitIdle()
	if got := r.chats.all(); len(got) != 2 || len(r.session.turns()) != 1 {
		t.Fatalf("answers %q, %d turns in the second", got, len(r.session.turns()))
	}
}

// An event both were given runs in the first, and not again in the second.
func TestAnEventTwoProcessesAreGivenRunsOnce(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.session.hold()
	e := says(operatorChat, "one question")
	r.send(e)
	r.waitTurns(1)
	first := r.alongside(laneHolder{process: "other", host: "elsewhere", pid: 1})
	if err := r.a.Send(e); err != nil {
		t.Fatal(err)
	}
	release()
	first.waitIdle()
	if err := first.a.Stop(); err != nil {
		t.Fatal(err)
	}
	after := says(operatorChat, "two")
	r.send(after)
	eventually(t, "the second takes over", func() bool {
		r.clock.advance(laneRetry)
		return r.statuses([]bus.Event{after})[store.TurnOK] == 1
	})
	r.waitIdle()
	if got := r.chats.all(); len(got) != 2 || len(r.session.turns()) != 1 {
		t.Fatalf("answers %q, %d turns in the second", got, len(r.session.turns()))
	}
}

// After a crash nobody waits: a holder that is gone from this machine holds
// nothing. One that cannot be looked at is waited out.
func TestADeadProcessHoldsNothing(t *testing.T) {
	host := thisProcess.host
	for _, c := range []struct {
		name  string
		held  laneHolder
		waits bool
	}{
		{"dead, on this machine", laneHolder{process: "p", host: host, pid: deadPID(t)}, false},
		{"its id is ours now", laneHolder{process: "p", host: host, pid: os.Getpid()}, false},
		{"alive, on this machine", laneHolder{process: "p", host: host, pid: os.Getppid()}, true},
		{"on another machine", laneHolder{process: "p", host: "elsewhere", pid: 1}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := laneAgent(t, "", nil)
			if ok, _, err := r.st.TakeLaneLease(store.LaneLease{AgentID: "a", Owner: "p/1", Process: c.held.process,
				Host: c.held.host, PID: c.held.pid, Until: r.clock.Now().Add(laneLease)}, r.clock.Now(), ""); err != nil || !ok {
				t.Fatal(ok, err)
			}
			_ = r.a.Stop()
			t.Setenv("KARMAX_COALESCE", "1ns")
			r.reboot()
			r.send(says(operatorChat, "hello"))
			if ran := waitFor(200*time.Millisecond, func() bool { return len(r.session.turns()) == 1 }); ran == c.waits {
				t.Fatalf("it ran at once: %v", ran)
			}
			r.clock.advance(laneLease + laneRetry)
			r.waitIdle()
			if n := len(r.session.turns()); n != 1 {
				t.Fatalf("%d turns", n)
			}
		})
	}
}

// A process that lost its hold to another, having slept through it, starts
// nothing more until it has it again, and then goes by what is on disk.
func TestAProcessThatLostItsHoldStartsNothing(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	r.a.after = func(time.Duration) <-chan time.Time { c := make(chan time.Time); close(c); return c }
	other := store.LaneLease{AgentID: "a", Owner: "q/1", Process: "q", Host: "elsewhere", PID: 1, Until: r.clock.Now().Add(time.Hour)}
	if ok, _, err := r.st.TakeLaneLease(other, r.clock.Now().Add(2*laneLease), ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.clock.advance(laneLease)
	eventually(t, "it notices", func() bool { l := r.a.laneSet(); l.mu.Lock(); defer l.mu.Unlock(); return !l.leased })
	eventually(t, "it runs", func() bool { return r.a.Status() == StatusRunning })
	r.send(says(operatorChat, "hello"))
	if waitFor(200*time.Millisecond, func() bool { return len(r.session.turns()) > 0 }) {
		t.Fatal("it ran a turn without its hold")
	}
	if err := r.st.LeaveLaneLease("q/1"); err != nil {
		t.Fatal(err)
	}
	r.a.mu.Lock()
	r.a.memoryModel, r.a.summaryModel = nil, nil
	r.a.mu.Unlock()
	r.clock.advance(laneRetry)
	r.waitIdle()
	if n := len(r.session.turns()); n != 1 {
		t.Fatalf("%d turns", n)
	}
}
