package daemon

import (
	"context"
	"errors"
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
	begunErrs  int   // so many looks at whether a command began fail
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

func (h *restartHosts) Begun(ctx context.Context, host sched.Host, sc sched.Config, id string) (bool, error) {
	if h.begunErrs > 0 {
		h.begunErrs--
		return false, errors.New("the host is busy")
	}
	if h.record != nil {
		return true, nil
	}
	return h.fakeHosts.Begun(ctx, host, sc, id)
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

// A job that was starting is run after all, unless its command may have begun: that is never run twice.
func TestAJobThatWasStartingIsQueuedAgainUnlessItsCommandBegan(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		container string
		edit      func(*Fleet, *restartHosts)
		state     string
		words     string
		events    []string
	}{
		"being shipped":                {"", nil, ledger.JobDone, "", []string{"requeued", "placed", "done"}},
		"a container that never began": {"created", nil, ledger.JobDone, "", []string{"requeued", "placed", "done"}},
		"its command runs":             {"running", nil, ledger.JobLost, "had begun", []string{"lost"}},
		"its command has ended":        {"exited", nil, ledger.JobLost, "had begun", []string{"lost"}},
		"only its record is left":      {"", func(_ *Fleet, h *restartHosts) { h.record = ptr(0) }, ledger.JobLost, "had begun", []string{"lost"}},
		"the host is busy first":       {"", func(_ *Fleet, h *restartHosts) { h.begunErrs = 1 }, ledger.JobDone, "", []string{"requeued", "placed", "done"}},
		"its files cannot go at first": {"created", func(_ *Fleet, h *restartHosts) { h.cleanErrs = 1 }, ledger.JobDone, "", []string{"requeued", "placed", "done"}},
		"no container, and no answer":  {"", func(_ *Fleet, h *restartHosts) { h.begunErrs = 99 }, ledger.JobLost, "does not say", []string{"lost"}},
		"the host never says":          {"created", func(_ *Fleet, h *restartHosts) { h.begunErrs = 99 }, ledger.JobLost, "does not say", []string{"lost"}},
		"queued again once before": {"", func(f *Fleet, _ *restartHosts) {
			if ok, err := f.db.RerunJob("j-1", "build-1", t0); !ok || err != nil {
				panic(err)
			}
			if err := f.db.UpdateJob("j-1", ledger.JobUpdate{State: ptr(ledger.JobStarting), Host: ptr("build-1"), Started: &t0}); err != nil {
				panic(err)
			}
		}, ledger.JobLost, "once before", []string{"lost"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, h := leftJob(t, ledger.JobStarting, c.container)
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
