package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// takenRig is a build host that can be woken, with two jobs that fill it, as the provider takes its machine away.
type takenRig struct {
	f     *Fleet
	hosts *fakeHosts
	wakes atomic.Int32
	wake  atomic.Bool // the wake command brings the machine back
	clock *latencyClock
	jobs  []string
}

func newTakenRig(t *testing.T) *takenRig {
	t.Helper()
	r := &takenRig{clock: &latencyClock{now: t0}}
	r.f, r.hosts, _ = jobFleet(t, func(c *config.Config) {
		bh := c.BuildHosts["build-1"]
		bh.Wake, bh.WakeTimeout = []string{"start", "build-1"}, time.Minute
		c.BuildHosts["build-1"] = bh
	})
	f, h := r.f, r.hosts
	h.hold = make(chan struct{})
	f.sched.clock = r.clock.Now
	f.wake.now = f.sched.clock
	f.wake.sleep = func(context.Context, time.Duration) {}
	f.wake.ping = func(context.Context, string) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.down {
			return errors.New("no answer")
		}
		return nil
	}
	f.wake.run = func(context.Context, []string) ([]byte, error) {
		r.wakes.Add(1)
		if !r.wake.Load() {
			return nil, errors.New("no capacity")
		}
		r.down(false)
		return nil, nil
	}
	for range 2 {
		r.jobs = append(r.jobs, submit(t, f, fleetapi.JobRequest{Cmd: "make", CPU: 4, MemGB: 8}, r.clock.Now()).ID)
	}
	r.tick(time.Second)
	r.until(t, func() bool {
		return jobState(t, f, r.jobs[0]).State == ledger.JobRunning && jobState(t, f, r.jobs[1]).State == ledger.JobRunning
	})
	return r
}

func jobEnded(t *testing.T, f *Fleet, id string) bool {
	return !slices.Contains(openJobStates, jobState(t, f, id).State)
}

func (r *takenRig) down(is bool) { r.hosts.mu.Lock(); r.hosts.down = is; r.hosts.mu.Unlock() }

// tick moves the clock on by d and ticks; a wake it started is over when it returns.
func (r *takenRig) tick(d time.Duration) {
	r.clock.mu.Lock()
	r.clock.now = r.clock.now.Add(d)
	r.clock.mu.Unlock()
	r.f.tickJobs(context.Background(), r.clock.Now())
	r.f.wake.wg.Wait()
}

func (r *takenRig) until(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it did not come to that")
		}
	}
}

// The machine is taken away with two jobs that fill it: a waiting job wakes it, the two end as lost with what happened
// and are not run again, and the waiting one runs there after that.
func TestAHostTakenAwayIsWokenAndItsJobsAreLost(t *testing.T) {
	t.Parallel()
	r := newTakenRig(t)
	f, h := r.f, r.hosts
	r.down(true)
	r.tick(10 * time.Second)
	f.cfg.Compute.PerAgent = 3
	next := submit(t, f, fleetapi.JobRequest{Cmd: "make next", CPU: 4, MemGB: 8}, r.clock.Now()).ID
	r.wake.Store(true)
	r.tick(10 * time.Second) // the second probe it misses
	if n := r.wakes.Load(); n != 1 {
		t.Fatalf("woken %d times, want once", n)
	}
	if got := jobState(t, f, next); got.State != ledger.JobQueued {
		t.Fatalf("placed before anyone looked at the host: %+v", got)
	}
	h.mu.Lock()
	h.exit = 255 // what docker says of a container that went down with its machine
	h.mu.Unlock()
	close(h.hold)
	r.until(t, func() bool { return jobEnded(t, f, r.jobs[0]) && jobEnded(t, f, r.jobs[1]) })
	for _, id := range r.jobs {
		got := jobState(t, f, id)
		if got.State != ledger.JobLost || got.ExitCode != nil || !strings.Contains(got.Error, "taken away") {
			t.Errorf("%+v", got)
		}
	}
	h.mu.Lock()
	h.exit = 0
	h.mu.Unlock()
	r.until(t, func() bool { r.tick(10 * time.Second); return jobState(t, f, next).State == ledger.JobDone })
	for _, id := range r.jobs {
		if n := h.did("start " + id); n != 1 {
			t.Errorf("job %s was started %d times", id, n)
		}
	}
}

// A host with jobs is woken though nothing waits: else they would stay open until their time limit.
func TestAHostTakenAwayIsWokenForItsOwnJobs(t *testing.T) {
	t.Parallel()
	r := newTakenRig(t)
	defer close(r.hosts.hold)
	r.down(true)
	r.tick(10 * time.Second)
	if n := r.wakes.Load(); n != 0 {
		t.Fatalf("woken at one missed probe: %d", n)
	}
	r.tick(10 * time.Second)
	r.tick(10 * time.Second) // within the backoff
	if n := r.wakes.Load(); n != 1 {
		t.Fatalf("woken %d times, want once", n)
	}
	r.tick(wakeBackoff)
	if n := r.wakes.Load(); n != 2 {
		t.Fatalf("woken %d times after the backoff, want twice", n)
	}
}

// Two missed probes were the network's: the jobs still run, are not ended or started again, and nothing is put on top of
// them.
func TestJobsOutliveAFaultOfTheNetwork(t *testing.T) {
	t.Parallel()
	r := newTakenRig(t)
	f, h := r.f, r.hosts
	f.cfg.Compute.PerAgent = 3
	next := submit(t, f, fleetapi.JobRequest{Cmd: "make next", CPU: 4, MemGB: 8}, r.clock.Now()).ID
	r.down(true)
	r.tick(10 * time.Second)
	r.tick(10 * time.Second)
	r.down(false)
	for range 4 {
		r.tick(10 * time.Second)
	}
	for _, id := range r.jobs {
		if got := jobState(t, f, id); got.State != ledger.JobRunning {
			t.Fatalf("%+v", got)
		}
	}
	if got := jobState(t, f, next); got.State != ledger.JobQueued {
		t.Fatalf("placed on a full host: %+v", got)
	}
	close(h.hold)
	r.until(t, func() bool { return jobEnded(t, f, r.jobs[0]) && jobEnded(t, f, r.jobs[1]) })
	for _, id := range r.jobs {
		if got := jobState(t, f, id); got.State != ledger.JobDone || h.did("start "+id) != 1 {
			t.Errorf("%+v, started %d times", got, h.did("start "+id))
		}
	}
}

// Which exit codes mean that the machine went, and which are the command's own.
func TestAnExitCodeOfTheMachineIsNotTheCommands(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		exit           int
		recorded, away bool
		want           string
	}{
		"255, not recorded":             {255, false, false, ledger.JobLost},
		"255 of the command":            {255, true, true, ledger.JobFailed},
		"killed, host never away":       {137, false, false, ledger.JobFailed},
		"killed as the host went":       {137, false, true, ledger.JobLost},
		"stopped as the host went":      {143, false, true, ledger.JobLost},
		"137 of the command":            {137, true, true, ledger.JobFailed},
		"failed by itself, away or not": {2, false, true, ledger.JobFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTakenRig(t)
			f, h := r.f, r.hosts
			id := r.jobs[0]
			if c.away {
				r.down(true)
				r.tick(10 * time.Second)
				r.tick(10 * time.Second)
				r.down(false)
			}
			h.mu.Lock()
			h.exit = c.exit
			if c.recorded {
				h.recorded = map[string]int{id: c.exit}
			}
			h.mu.Unlock()
			close(h.hold)
			r.until(t, func() bool { return jobEnded(t, f, id) })
			got := jobState(t, f, id)
			if got.State != c.want || (got.ExitCode == nil) != (c.want == ledger.JobLost) {
				t.Errorf("%+v", got)
			}
		})
	}
}

// restarted has agent-03 wanting opus, back after a restart at the switch dialog on screen, with no status line drawn.
func restarted(t *testing.T, screen string) (*Fleet, *box) {
	t.Helper()
	f, boxes, _ := newFleet(t)
	if err := f.SetModel("agent-03", "opus", t0); err != nil {
		t.Fatal(err)
	}
	b := boxes["agent-03"]
	f.Tick(context.Background(), t0)
	b.mu.Lock()
	b.obs.Status, b.obs.Proc, b.obs.Screen, b.screen, b.calls = nil, "another process", screen, screen, nil
	b.mu.Unlock()
	return f, b
}

// A session that a restart brings back at the switch dialog is answered for the model it should run.
func TestARestartedSessionAtTheSwitchDialogIsAnswered(t *testing.T) {
	t.Parallel()
	for name, screen := range switchScreens(t) {
		for what, c := range map[string]struct{ screen, want string }{
			"its model":         {screen, "keys 1"},
			"another model":     {strings.ReplaceAll(screen, "Opus 5.6", "Haiku 5.5"), "keys Escape"},
			"an unknown layout": {strings.ReplaceAll(screen, "2. No, go back", "2. Maybe"), ""},
		} {
			f, b := restarted(t, c.screen)
			f.Tick(context.Background(), t0.Add(30*time.Second))
			got := calls(b, "keys", "prompt")
			if c.want == "" && len(got) != 0 || c.want != "" && !slices.Equal(got, []string{c.want}) {
				t.Errorf("%s, %s: %q, want %q", name, what, got, c.want)
			}
		}
	}
}

// The dialog is a person's while they are at the pane, or were a moment ago.
func TestAPersonsSwitchDialogIsLeftToThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, b := restarted(t, live2356)
	b.mu.Lock()
	b.obs.Attached = true
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(30*time.Second))
	b.mu.Lock()
	b.obs.Attached = false
	b.mu.Unlock()
	f.Tick(ctx, t0.Add(time.Minute))
	if got := calls(b, "keys", "prompt"); len(got) != 0 {
		t.Fatalf("pressed %q", got)
	}
	f.Tick(ctx, t0.Add(time.Minute+handsAway))
	if got := calls(b, "keys"); !slices.Equal(got, []string{"keys 1"}) {
		t.Fatalf("once they had left: %q", got)
	}
}

// A dialog for another model that stands before the brief is left, and the brief goes in on the task's model.
func TestABriefGetsPastADialogThatStoodThere(t *testing.T) {
	t.Parallel()
	f, boxes := dialogFleet(t, live2356, true)
	b := boxes["agent-03"]
	b.mu.Lock()
	b.screen = strings.ReplaceAll(live2356, "Opus 5.6", "Haiku 5.5")
	b.mu.Unlock()
	if d := reconcile.Blocking(b.screen); d != reconcile.SwitchDialog {
		t.Fatalf("the screen shows %q", d)
	}
	rep, err := f.Run(context.Background(), RunRequest{Brief: "do a thing", Model: "opus", Task: "T-1"}, t0)
	if err != nil || rep.Agent != "agent-03" {
		t.Fatalf("%+v, %v", rep, err)
	}
	if got := calls(b, "keys", "prompt"); len(got) < 3 || !slices.Equal(got[:3], []string{"keys Escape", "prompt /model opus", "keys 1"}) {
		t.Fatalf("%q", got)
	}
}

// A host that answers again in the very tick that wakes it may still run its jobs: nothing is placed on top of them
// before a probe has listed them.
func TestNothingIsPlacedOnAHostThatCameBackBeforeItWasLookedAt(t *testing.T) {
	t.Parallel()
	r := newTakenRig(t)
	defer close(r.hosts.hold)
	f := r.f
	f.cfg.Compute.PerAgent = 3
	next := submit(t, f, fleetapi.JobRequest{Cmd: "make next", CPU: 4, MemGB: 8}, r.clock.Now()).ID
	r.down(true)
	r.tick(10 * time.Second)
	f.wake.ping = func(context.Context, string) error { return nil }
	waking := make(chan struct{})
	f.wake.run = func(context.Context, []string) ([]byte, error) { <-waking; return nil, nil }
	r.clock.mu.Lock()
	r.clock.now = r.clock.now.Add(10 * time.Second)
	r.clock.mu.Unlock()
	f.tickJobs(context.Background(), r.clock.Now())
	close(waking)
	f.wake.wg.Wait()
	if got := jobState(t, f, next); got.State != ledger.JobQueued {
		t.Fatalf("placed on a host nobody had looked at: %+v", got)
	}
}
