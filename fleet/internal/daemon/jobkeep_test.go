package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// A host kept for a large job stays kept for it over a restart of fleetd, the queue says so, and nothing starts twice.
func TestAKeptHostOutlivesARestart(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) {
		bh := c.BuildHosts["build-1"]
		bh.Capacity.CPU = 7
		c.BuildHosts["build-1"] = bh
		c.Compute.PerAgent = 0
	})
	hosts.hold = make(chan struct{})
	ctx := context.Background()
	var passed atomic.Int64 // runners read the clock while it moves
	clock := func() time.Time { return t0.Add(time.Duration(passed.Load())) }
	f.sched.clock = clock
	tick := func(f *Fleet, at time.Duration) {
		t.Helper()
		passed.Store(int64(at))
		f.tickJobs(ctx, t0.Add(at))
	}
	why := func(f *Fleet, id string) string {
		t.Helper()
		b, err := f.JobBoard(fleetapi.JobQuery{State: ledger.JobQueued})
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range b.Jobs {
			if j.ID == id {
				return j.Why
			}
		}
		return "not queued"
	}
	running := func(f *Fleet, id string) {
		t.Helper()
		for range 500 {
			if jobState(t, f, id).State == ledger.JobRunning {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("job %s does not run: %+v", id, jobState(t, f, id))
	}

	first := submit(t, f, fleetapi.JobRequest{Cmd: "make first", CPU: 4, TimeoutS: 3 * 3600}, t0)
	tick(f, time.Second)
	running(f, first.ID)
	big := submit(t, f, fleetapi.JobRequest{Cmd: "make big", CPU: 6}, t0.Add(time.Minute))
	tick(f, 2*time.Minute)
	if got := why(f, big.ID); got != "needs 6 of 7 processors, no host has that free now" {
		t.Errorf("before 30 minutes: %q", got)
	}
	tick(f, 32*time.Minute)
	want := "needs 6 of 7 processors, build-1 is kept for it from " + t0.Add(32*time.Minute).Format("15:04")
	if got := why(f, big.ID); got != want {
		t.Errorf("after 30 minutes: %q, want %q", got, want)
	}
	small := submit(t, f, fleetapi.JobRequest{Cmd: "make small", CPU: 2}, t0.Add(33*time.Minute))
	tick(f, 34*time.Minute)
	if st := jobState(t, f, small.ID).State; st != ledger.JobQueued {
		t.Errorf("a job without a usual time on the kept host: %s", st)
	}

	f.StopJobs()
	g := again(t, f, nil)
	g.sched.hosts, g.sched.clock, g.stopLook = hosts, clock, time.Millisecond
	tick(g, 40*time.Minute)
	if got := why(g, big.ID); got != want {
		t.Errorf("after the restart: %q, want %q", got, want)
	}
	if st := jobState(t, g, small.ID).State; st != ledger.JobQueued {
		t.Errorf("after the restart the small job is %s", st)
	}

	close(hosts.hold)
	g.sched.wg.Wait()
	f.sched.wg.Wait()
	for i := range 4 {
		tick(g, 50*time.Minute+time.Duration(i)*time.Minute)
		g.sched.wg.Wait()
	}
	for _, j := range []*fleetapi.Job{first, big, small} {
		if n := hosts.did("start " + j.ID + " "); n != 1 {
			t.Errorf("job %s (%s) started %d times", j.ID, j.Cmd, n)
		}
		if st := jobState(t, g, j.ID).State; st != ledger.JobDone {
			t.Errorf("job %s (%s): %s", j.ID, j.Cmd, st)
		}
	}
	if b, s := jobState(t, g, big.ID), jobState(t, g, small.ID); s.Started.Before(b.Started) {
		t.Errorf("the small job started at %s, before the large one at %s", s.Started, b.Started)
	}
	if ks, err := g.db.JobKeeps(); err != nil || len(ks) != 0 {
		t.Errorf("still kept: %v %v", ks, err)
	}
}

// A job's usual time is what its command took in the project's last runs that succeeded.
func TestPlacementKnowsAJobsUsualTime(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	add := func(id, project, repo, state string, took time.Duration) ledger.Job {
		t.Helper()
		j := ledger.Job{ID: id, Project: project, Repo: repo, Agent: "agent-03", Kind: ledger.JobTest, Cmd: "make test", Queued: t0}
		if err := f.db.AddJob(j); err != nil {
			t.Fatal(err)
		}
		if took > 0 {
			start, end := t0, t0.Add(took)
			if err := f.db.UpdateJob(id, ledger.JobUpdate{State: &state, Started: &start, Ended: &end}); err != nil {
				t.Fatal(err)
			}
		}
		return j
	}
	add("j1", "shop", "", ledger.JobDone, 4*time.Minute)
	add("j2", "shop", "", ledger.JobDone, 6*time.Minute)
	add("j3", "shop", "", ledger.JobDone, 50*time.Minute)
	add("j4", "shop", "", ledger.JobFailed, time.Second)
	add("j5", "", "tools", ledger.JobDone, 2*time.Minute)
	for _, c := range []struct {
		job  ledger.Job
		want time.Duration
	}{
		{add("q1", "shop", "", "", 0), 6 * time.Minute},
		{add("q2", "maps", "", "", 0), 0},
		{add("q3", "", "tools", "", 0), 2 * time.Minute},
		{add("q4", "", "", "", 0), 0},
	} {
		js := []sched.Job{toSched(c.job)}
		f.setUsual(js, map[string]ledger.Job{c.job.ID: c.job})
		if js[0].Usual != c.want {
			t.Errorf("%s: %s, want %s", c.job.ID, js[0].Usual, c.want)
		}
	}
}
