package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// restartHosts is a build host as a fleetd finds it after a restart.
type restartHosts struct {
	*fakeHosts
	record     *int  // the exit code on the host
	recordErrs int   // so many looks at it fail
	cleanErrs  int   // so many cleanups fail
	stopErr    error // Stop fails
	atCleanup  func(id string)
}

func (h *restartHosts) Recorded(context.Context, sched.Host, sched.Config, string) (int, bool, error) {
	if h.recordErrs > 0 {
		h.recordErrs--
		return 0, false, errors.New("the host is busy")
	}
	if h.record == nil {
		return 0, false, nil
	}
	return *h.record, true, nil
}

func (h *restartHosts) Stop(ctx context.Context, host sched.Host, id string) (bool, error) {
	if h.stopErr != nil {
		return false, h.stopErr
	}
	return h.fakeHosts.Stop(ctx, host, id)
}

func (h *restartHosts) Cleanup(ctx context.Context, host sched.Host, sc sched.Config, id string) error {
	if h.cleanErrs > 0 {
		h.cleanErrs--
		return errors.New("the host is busy")
	}
	if h.atCleanup != nil {
		h.atCleanup(id)
	}
	return h.fakeHosts.Cleanup(ctx, host, sc, id)
}

func (h *restartHosts) Follow(ctx context.Context, host sched.Host, sc sched.Config, id string, w, e io.Writer) (int, error) {
	if ctx.Err() != nil { // as docker logs under a context that is over
		return 0, ctx.Err()
	}
	return h.fakeHosts.Follow(ctx, host, sc, id, w, e)
}

// leftJob is job j-1 as a fleetd that stopped left it, in state since t0 with a limit of an hour, and its container in
// the state container, "" for none.
func leftJob(t *testing.T, state, container string) (*Fleet, *restartHosts) {
	t.Helper()
	f, fake, _ := jobFleet(t, nil)
	h := &restartHosts{fakeHosts: fake}
	f.sched.hosts = h
	if err := f.db.AddJob(ledger.Job{ID: "j-1", Task: "T1", Agent: "agent-03", Kind: "build", Cmd: "make", Dir: "/work/wt/shop", Timeout: time.Hour, CPU: 2, MemGB: 4, DiskGB: 10, Queued: t0}); err != nil {
		t.Fatal(err)
	}
	logPath := f.jobLogPath("j-1")
	u := ledger.JobUpdate{State: &state, Host: ptr("build-1"), Started: &t0}
	if state == ledger.JobRunning {
		u.LogPath = &logPath
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			t.Fatal(err)
		}
		lf, err := openJobLog(logPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(lf, "until the stop\n")
		lf.Close()
	}
	if err := f.db.UpdateJob("j-1", u); err != nil {
		t.Fatal(err)
	}
	if container != "" {
		fake.containers["build-1"] = []sched.Container{{ID: "c-j-1", Job: "j-1", State: container, Owner: f.schedConfig().OwnerOn("build-1")}}
	}
	return f, h
}

// jobEvents are the kinds of the events about jobs, in order, without fleet.job.
func jobEvents(t *testing.T, f *Fleet) (l []string) {
	t.Helper()
	evs, err := f.Events(EventsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if k, ok := strings.CutPrefix(e.Kind, "fleet.job."); ok {
			l = append(l, k)
		}
	}
	return l
}

func (f *Fleet) tickJobsAt(at time.Time) {
	f.sched.clock = func() time.Time { return at }
	f.tickJobs(context.Background(), at)
	f.sched.wg.Wait()
}

// A fleetd that stops while it cleans up after a job must have written its result by then.
func TestAJobsResultIsWrittenBeforeItsContainerGoes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit func(*restartHosts)
		cmd  string
		want string
	}{
		"done":   {nil, "make", ledger.JobDone},
		"failed": {nil, "make fail", ledger.JobFailed},
		"never started": {func(h *restartHosts) {
			h.src = "/nonexistent"
		}, "make", ledger.JobFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, fake, _ := jobFleet(t, nil)
			h := &restartHosts{fakeHosts: fake}
			if c.edit != nil {
				c.edit(h)
			}
			f.sched.hosts = h
			var at []string
			h.atCleanup = func(id string) { at = append(at, jobState(t, f, id).State) }
			submit(t, f, fleetapi.JobRequest{Cmd: c.cmd}, t0)
			f.tickJobsAt(t0.Add(time.Second))
			if !slices.Equal(at, []string{c.want}) {
				t.Errorf("at its cleanup the ledger says %q, want %q", at, c.want)
			}
		})
	}
}

func TestARunningJobWithoutAContainerHasTheResultItRecorded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		record *int
		errs   int
		ticks  int
		state  string
		words  string
	}{
		"exit 0":                    {ptr(0), 0, 1, ledger.JobDone, ""},
		"exit 3":                    {ptr(3), 0, 1, ledger.JobFailed, "exit 3"},
		"no record":                 {nil, 0, 1, ledger.JobLost, "how it ended is not known"},
		"a host that is busy first": {ptr(3), 1, 1, ledger.JobRunning, ""},
		"and answers later":         {ptr(3), 1, 2, ledger.JobFailed, "exit 3"},
		"a host that never says":    {ptr(3), 99, 4, ledger.JobLost, "how it ended is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, h := leftJob(t, ledger.JobRunning, "")
			h.record, h.recordErrs = c.record, c.errs
			for i := range c.ticks {
				f.tickJobsAt(t0.Add(time.Duration(i+1) * time.Minute))
			}
			got := jobState(t, f, "j-1")
			if got.State != c.state || !strings.Contains(got.Error, c.words) || c.words == "" && got.Error != "" {
				t.Fatalf("%+v", got)
			}
			if known := c.state == ledger.JobDone || c.state == ledger.JobFailed; known != (got.ExitCode != nil) || known && *got.ExitCode != *c.record {
				t.Errorf("exit code %v", got.ExitCode)
			}
			want := []string{c.state}
			if c.state == ledger.JobRunning {
				want = nil
			}
			if evs := jobEvents(t, f); !slices.Equal(evs, want) || h.did("start") != 0 {
				t.Errorf("events %q, calls %q", evs, h.calls)
			}
			if b, err := os.ReadFile(f.jobLogPath("j-1")); err != nil || !strings.Contains(string(b), "until the stop") {
				t.Errorf("its log: %q, %v", b, err)
			}
		})
	}
}

// A job that was starting is run after all only when the ledger says that docker never got its command. What is on the
// host, or is not, changes nothing about that.
func TestAJobThatWasStartingIsQueuedAgainOnlyWhenDockerNeverGotIt(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for name, c := range map[string]struct {
		handed *bool
		edit   func(*Fleet, *restartHosts)
		state  string
		words  string
		events []string
	}{
		"not given to docker":          {&no, nil, ledger.JobDone, "", []string{"requeued", "placed", "done"}},
		"its files cannot go at first": {&no, func(_ *Fleet, h *restartHosts) { h.cleanErrs = 1 }, ledger.JobDone, "", []string{"requeued", "placed", "done"}},
		"given to docker":              {&yes, nil, ledger.JobLost, "given the job's command to docker", []string{"lost"}},
		"placed by an older fleetd":    {nil, nil, ledger.JobLost, "did not note", []string{"lost"}},
		"queued again once before": {&no, func(f *Fleet, _ *restartHosts) {
			if ok, err := f.db.RerunJob("j-1", "build-1", t0); !ok || err != nil {
				panic(err)
			}
			if err := f.db.UpdateJob("j-1", ledger.JobUpdate{State: ptr(ledger.JobStarting), Host: ptr("build-1"), Started: &t0, Handed: &no}); err != nil {
				panic(err)
			}
		}, ledger.JobLost, "once before", []string{"lost"}},
	} {
		for _, container := range []string{"", "created", "running", "exited"} {
			t.Run(name+", container "+container, func(t *testing.T) {
				t.Parallel()
				f, h := leftJob(t, ledger.JobStarting, container)
				if err := f.db.UpdateJob("j-1", ledger.JobUpdate{Started: &t0, Handed: c.handed, Error: ptr("")}); err != nil {
					t.Fatal(err)
				}
				if c.edit != nil {
					c.edit(f, h)
				}
				for i := range 4 { // past the ten minutes a start may take, and at last past its limit
					f.tickJobsAt(t0.Add(time.Duration(i+1) * 21 * time.Minute))
				}
				got := jobState(t, f, "j-1")
				if got.State != c.state || !strings.Contains(got.Error, c.words) || c.words == "" && got.Error != "" {
					t.Errorf("%+v", got)
				}
				if evs := jobEvents(t, f); !slices.Equal(evs, c.events) {
					t.Errorf("events %q, want %q", evs, c.events)
				}
				want := 0
				if c.state == ledger.JobDone {
					want = 1
				}
				if n := h.did("start"); n != want {
					t.Errorf("started %d times, want %d: %q", n, want, h.calls)
				}
				if len(h.containers["build-1"]) != 0 {
					t.Errorf("left on the host: %+v", h.containers)
				}
			})
		}
	}
}

// cutHosts is a build host whose docker and ssh die with the fleetd that is being stopped, at one point of a job.
type cutHosts struct {
	*fakeHosts
	f        *Fleet
	at       string
	late     bool // fleetd hears of its stop only after its children died
	gone     bool // and the container goes too
	cut      bool
	commands int // how often docker ran the command
	cleaned  int // cleanups by the fleetd that was stopped
}

var errCut = errors.New("docker: signal: terminated")

func (h *cutHosts) here(at string) error {
	if h.cut { // everything that the stopped fleetd runs dies
		return errCut
	}
	if at != h.at {
		return nil
	}
	h.cut = true
	if h.gone {
		h.mu.Lock()
		h.containers = map[string][]sched.Container{}
		h.mu.Unlock()
	}
	if h.late {
		go func() { time.Sleep(20 * time.Millisecond); h.f.StopJobs() }()
	} else {
		h.f.StopJobs()
	}
	return errCut
}

func (h *cutHosts) Ship(ctx context.Context, agent, dir string, host sched.Host, sc sched.Config, id, image string) (shipped, error) {
	if err := h.here("ship"); err != nil {
		return shipped{}, err
	}
	return h.fakeHosts.Ship(ctx, agent, dir, host, sc, id, image)
}

func (h *cutHosts) Start(ctx context.Context, host sched.Host, sc sched.Config, j sched.Job, image string, ms []sched.CacheMount, env []byte, handed func() error) error {
	if err := h.here("env"); err != nil {
		return err
	}
	if err := handed(); err != nil {
		return err
	}
	if err := h.here("before docker"); err != nil {
		return err
	}
	if err := h.fakeHosts.Start(ctx, host, sc, j, image, ms, env, func() error { return nil }); err != nil {
		return err
	}
	h.commands++
	return h.here("docker")
}

func (h *cutHosts) Follow(ctx context.Context, host sched.Host, sc sched.Config, id string, w, e io.Writer) (int, error) {
	if err := h.here("follow"); err != nil {
		return 0, err
	}
	return h.fakeHosts.Follow(ctx, host, sc, id, w, e)
}

func (h *cutHosts) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if h.cut {
		return nil, errCut
	}
	return h.fakeHosts.Containers(ctx, host)
}

func (h *cutHosts) Cleanup(ctx context.Context, host sched.Host, sc sched.Config, id string) error {
	if h.cut {
		h.cleaned++
	}
	return h.fakeHosts.Cleanup(ctx, host, sc, id)
}

// A stop that kills docker under fleetd, at each point of a start, with the container left or gone: no command runs twice.
func TestAStopThatHitsDockerRunsNoCommandTwice(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]struct {
		state    string
		commands int
	}{
		"ship": {ledger.JobDone, 1}, "env": {ledger.JobDone, 1}, "before docker": {ledger.JobLost, 0}, "docker": {ledger.JobLost, 1}, "follow": {"", 1},
	} {
		for _, late := range []bool{false, true} {
			for _, gone := range []bool{false, true} {
				for _, temp := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s, late %v, gone %v, temporary host %v", at, late, gone, temp), func(t *testing.T) {
						t.Parallel()
						f, fake, _ := jobFleet(t, nil)
						f.stopLook = 5 * time.Second
						if temp {
							b := f.cfg.BuildHosts["build-1"]
							b.Private = ptr(true)
							f.temps.m = map[string]tempHost{"build-1": {BuildHost: b, until: t0.Add(24 * time.Hour)}}
							delete(f.cfg.BuildHosts, "build-1")
						}
						h := &cutHosts{fakeHosts: fake, f: f, at: at, late: late, gone: gone}
						f.sched.hosts = h
						j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
						f.tickJobsAt(t0)
						if !h.cut || h.cleaned != 0 {
							t.Fatalf("cut %v, %d cleanups by the fleetd that stops", h.cut, h.cleaned)
						}
						if got := jobState(t, f, j.ID); got.State != ledger.JobStarting && got.State != ledger.JobRunning {
							t.Fatalf("the fleetd that stops ended it: %+v", got)
						}
						f.tickJobsAt(t0.Add(time.Minute)) // it does nothing more
						// The next fleetd, on the same ledger.
						h.cut, h.at = false, ""
						f.sched.halt, f.sched.seen, f.sched.down, f.sched.probe, f.sched.last, f.stopLook = nil, nil, nil, nil, time.Time{}, time.Millisecond
						for i := range 4 {
							f.tickJobsAt(t0.Add(time.Duration(i+1) * 2 * time.Minute))
						}
						got := jobState(t, f, j.ID)
						state := want.state
						if state == "" { // it was running: followed, or lost with its container, which left no record
							if state = ledger.JobDone; gone {
								state = ledger.JobLost
							}
						}
						if got.State != state || h.commands != want.commands {
							t.Errorf("%s %q, and the command ran %d times: %q", got.State, got.Error, h.commands, h.calls)
						}
					})
				}
			}
		}
	}
}

// What really fails at a start is still an error, not a stop.
func TestAStartThatFailsWithoutAStop(t *testing.T) {
	t.Parallel()
	f, fake, _ := jobFleet(t, nil)
	h := &cutHosts{fakeHosts: fake, f: f, at: "docker"}
	f.sched.hosts = failingStart{h}
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobsAt(t0)
	if got := jobState(t, f, j.ID); got.State != ledger.JobFailed || !strings.Contains(got.Error, "no such image") {
		t.Errorf("%+v", got)
	}
}

type failingStart struct{ *cutHosts }

func (failingStart) Start(_ context.Context, _ sched.Host, _ sched.Config, _ sched.Job, _ string, _ []sched.CacheMount, _ []byte, handed func() error) error {
	return errors.Join(handed(), errors.New("no such image"))
}

func TestATimeLimitThatPassedWhileNoFleetdRan(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		container string
		edit      func(*restartHosts)
		state     string
		words     string
		log       string
	}{
		"it still runs":            {"running", nil, ledger.JobTimeout, "ran past its 1h0m0s timeout", "building j-1\nall of it\n"},
		"it ended by itself":       {"exited", nil, ledger.JobDone, "", "building j-1\nall of it\n"},
		"it cannot be stopped":     {"running", func(h *restartHosts) { h.stopErr = errors.New("busy") }, ledger.JobTimeout, "could not be read", "until the stop\n"},
		"its host does not answer": {"running", func(h *restartHosts) { h.down = true }, ledger.JobTimeout, "ran past its 1h0m0s timeout", "until the stop\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, h := leftJob(t, ledger.JobRunning, c.container)
			h.say = "all of it\n"
			if c.edit != nil {
				c.edit(h)
			}
			f.tickJobsAt(t0.Add(2 * time.Hour))
			got := jobState(t, f, "j-1")
			if got.State != c.state || !strings.Contains(got.Error, c.words) || c.words == "" && got.Error != "" {
				t.Errorf("%+v", got)
			}
			if evs := jobEvents(t, f); !slices.Equal(evs, []string{c.state}) {
				t.Errorf("events %q", evs)
			}
			if b, err := os.ReadFile(f.jobLogPath("j-1")); err != nil || !strings.Contains(string(b), c.log) {
				t.Errorf("its log: %q, %v", b, err)
			}
			if len(h.containers["build-1"]) != 0 {
				t.Errorf("left on the host: %+v", h.containers)
			}
		})
	}
}

// slowStop is a build host that takes its time to stop a container, or to give its log, until it is told to go on.
type slowStop struct {
	*restartHosts
	at       string
	in, goOn chan struct{}
}

func (h *slowStop) wait(ctx context.Context, at string) error {
	if at != h.at {
		return nil
	}
	close(h.in)
	select {
	case <-h.goOn:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *slowStop) Stop(ctx context.Context, host sched.Host, id string) (bool, error) {
	if err := h.wait(ctx, "stop"); err != nil {
		return false, err
	}
	return h.restartHosts.Stop(ctx, host, id)
}

func (h *slowStop) Follow(ctx context.Context, host sched.Host, sc sched.Config, id string, w, e io.Writer) (int, error) {
	if err := h.wait(ctx, "log"); err != nil {
		return 0, err
	}
	return h.restartHosts.Follow(ctx, host, sc, id, w, e)
}

// The next ticks leave the runner alone that ends an overdue job: its log is read to the end.
func TestTheNextTickLetsAnOverdueJobsLogBeRead(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"stop", "log"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			f, h := leftJob(t, ledger.JobRunning, "running")
			h.say = "all of it\n"
			slow := &slowStop{restartHosts: h, at: at, in: make(chan struct{}), goOn: make(chan struct{})}
			f.sched.hosts = slow
			now := t0.Add(2 * time.Hour)
			f.sched.clock = func() time.Time { return now }
			f.tickJobs(context.Background(), now)
			<-slow.in
			for i := range 3 {
				f.tickJobs(context.Background(), now.Add(time.Duration(i+1)*time.Minute))
			}
			close(slow.goOn)
			f.sched.wg.Wait()
			if got := jobState(t, f, "j-1"); got.State != ledger.JobTimeout || strings.Contains(got.Error, "could not be read") {
				t.Errorf("%+v", got)
			}
			if b, err := os.ReadFile(f.jobLogPath("j-1")); err != nil || !strings.Contains(string(b), "all of it") {
				t.Errorf("its log: %q, %v", b, err)
			}
		})
	}
}

// Who reads the events is told whether a job that lost its host runs a second time.
func TestAJobWhoseHostWentAwaySaysWhetherItHadBegun(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for name, c := range map[string]struct {
		state  string
		handed *bool
		want   string
	}{
		"running":             {ledger.JobRunning, &yes, "it had begun and runs again from the start"},
		"given to docker":     {ledger.JobStarting, &yes, "it had begun and runs again from the start"},
		"not known":           {ledger.JobStarting, nil, "it had begun and runs again from the start"},
		"not given to docker": {ledger.JobStarting, &no, "went away before its command began"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := leftJob(t, c.state, "")
			if err := f.db.UpdateJob("j-1", ledger.JobUpdate{Started: &t0, Handed: c.handed, Error: ptr("")}); err != nil {
				t.Fatal(err)
			}
			j, err := f.db.GetJob("j-1")
			if err != nil {
				t.Fatal(err)
			}
			if !f.rerunJob(*j, t0) {
				t.Fatal("not queued again")
			}
			evs, err := f.Events(EventsQuery{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(evs, func(e ledger.Event) bool {
				return e.Kind == "fleet.job.requeued" && strings.Contains(e.Detail, c.want)
			}) {
				t.Errorf("%+v", evs)
			}
		})
	}
}
