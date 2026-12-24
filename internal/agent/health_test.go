package agent

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// restarting is an agent whose pauses before a restart are recorded, and last
// until the test ends them.
func restarting(t *testing.T) (a *Agent, ask func(chat, text string), works *atomic.Bool, pauses chan time.Duration, over chan time.Time) {
	t.Helper()
	works = &atomic.Bool{}
	pauses, over = make(chan time.Duration, 100), make(chan time.Time)
	a, ask, _ = answering(t, echoOf)
	a.after = func(d time.Duration) <-chan time.Time { pauses <- d; return over }
	a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		if works.Load() {
			return "fine", nil, nil
		}
		return "", nil, errors.New("no answer from the model")
	}})
	return a, ask, works, pauses, over
}

// failThrice has three messages fail, which restarts the agent, and returns how
// long it pauses first.
func failThrice(t *testing.T, a *Agent, ask func(chat, text string), pauses chan time.Duration) time.Duration {
	t.Helper()
	eventually(t, "it runs", func() bool { return a.Status() == StatusRunning })
	for range 3 {
		ask("op-1", "hello")
	}
	select {
	case d := <-pauses:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("it never restarted")
		return 0
	}
}

// The pause before a restart doubles while restarts do not help. One turn that
// works is the end of that: the next trouble is met as the first was.
func TestATurnThatWorksResetsTheRestartPause(t *testing.T) {
	a, ask, works, pauses, over := restarting(t)
	for i, want := range []time.Duration{2, 4, 8} {
		if d := failThrice(t, a, ask, pauses); d != want*time.Second {
			t.Fatalf("pause %d is %v, want %v", i+1, d, want*time.Second)
		}
		over <- time.Time{}
	}
	eventually(t, "it runs", func() bool { return a.Status() == StatusRunning })
	works.Store(true)
	ask("op-1", "hello")
	eventually(t, "a turn works", func() bool { a.mu.RLock(); defer a.mu.RUnlock(); return a.restartsInRow == 0 })
	works.Store(false)
	if d := failThrice(t, a, ask, pauses); d != 2*time.Second {
		t.Fatalf("after a turn that worked it pauses %v, want 2s", d)
	}
	if n := a.Snapshot().Restarts; n != 4 {
		t.Errorf("%d restarts are shown, want all 4", n)
	}
	over <- time.Time{}
}

// The model answering again ends the pause.
func TestTheModelsRecoveryWakesAPausedAgent(t *testing.T) {
	a, ask, works, pauses, _ := restarting(t)
	failThrice(t, a, ask, pauses)
	eventually(t, "it is stopped", func() bool { return a.Status() == StatusStopped })
	works.Store(true)
	a.ModelBack()
	eventually(t, "it runs again", func() bool { return a.Status() == StatusRunning })
	a.ModelBack() // nothing to wake is nothing to do
}

// With lanes, the same news ends their outage without waiting for a question.
func TestTheModelsRecoveryEndsAnOutage(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	r.failOn("")
	r.send(says(operatorChat, "hello"))
	r.waitOut(true)
	r.recovered()
	r.a.ModelBack()
	r.waitIdle()
	if n := r.probes(); n != 1 {
		t.Fatalf("asked %d times", n)
	}
}
