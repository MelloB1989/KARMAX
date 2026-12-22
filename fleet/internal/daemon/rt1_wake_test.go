package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// slowHosts is e2eHosts whose probe fails while slow is set, though the host answers the wake's ping.
type slowHosts struct {
	e2eHosts
	slow *atomic.Bool
}

func (h slowHosts) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if h.slow.Load() {
		return nil, errors.New("docker: signal: killed")
	}
	return h.e2eHosts.Containers(ctx, host)
}

// A host that answered a minute ago and has since stopped is woken at the first tick after a job queues, not after the grace window.
func TestWakeE2EAStoppedHostIsWokenWithinOneProbe(t *testing.T) {
	t.Parallel()
	r := newWakeE2E(t, time.Minute, "build-1")
	f := r.f
	f.cfg.Compute.Every = 30 * time.Second
	r.mark(t, "up", "build-1")
	f.tickJobs(context.Background(), t0)
	r.unmark(t, "up", "build-1") // idle-stopped
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0.Add(31*time.Second))
	f.tickJobs(context.Background(), t0.Add(31*time.Second))
	f.wake.wg.Wait()
	if n := r.wakesOf("build-1"); n != 1 {
		t.Fatalf("wakes within one probe of the job = %d, want 1 (calls %q)", n, r.calls())
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("placed on a host that did not answer: %+v", got)
	}
	f.tickJobs(context.Background(), t0.Add(61*time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.Host != "build-1" || got.State != ledger.JobDone {
		t.Fatalf("after build-1 woke: %+v", got)
	}
}

// A host that misses a probe but answers the wake's ping is slow, not stopped: it takes the job and is not woken.
func TestWakeE2EASlowHostIsNotWoken(t *testing.T) {
	t.Parallel()
	r := newWakeE2E(t, time.Minute, "build-1")
	f := r.f
	f.cfg.Compute.Every = 30 * time.Second
	slow := &atomic.Bool{}
	f.sched.hosts = slowHosts{e2eHosts{r.hosts, r}, slow}
	r.mark(t, "up", "build-1")
	f.tickJobs(context.Background(), t0)
	slow.Store(true)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0.Add(31*time.Second))
	f.tickJobs(context.Background(), t0.Add(31*time.Second))
	f.wake.wg.Wait()
	f.sched.wg.Wait()
	if n := r.wakesOf("build-1"); n != 0 {
		t.Fatalf("a slow host was woken %d times", n)
	}
	if got := jobState(t, f, j.ID); got.Host != "build-1" || got.State != ledger.JobDone {
		t.Fatalf("the slow host did not take the job: %+v", got)
	}
}

// A stopped host is logged once when it stops answering and once when it answers again, not at every probe.
func TestADownBuildHostIsLoggedOnceEachWay(t *testing.T) {
	t.Parallel()
	r := newWakeE2E(t, time.Minute, "build-1")
	f := r.f
	f.cfg.Compute.Every = 30 * time.Second
	at := t0
	tick := func(n int) {
		for range n {
			f.tickJobs(context.Background(), at)
			at = at.Add(32 * time.Second)
		}
	}
	tick(5)
	r.mark(t, "up", "build-1")
	tick(3)
	r.unmark(t, "up", "build-1")
	tick(4)
	count := func(sub string) int {
		r.mu.Lock()
		defer r.mu.Unlock()
		n := 0
		for _, l := range r.logs {
			if strings.HasPrefix(l, "build host build-1") && strings.Contains(l, sub) {
				n++
			}
		}
		return n
	}
	if n := count("does not answer"); n != 2 {
		t.Errorf("logged down %d times, want 2 (once per stop): %q", n, r.logs)
	}
	if n := count("answers again"); n != 1 {
		t.Errorf("logged back up %d times, want 1: %q", n, r.logs)
	}
	if n := count("build host does not answer"); n != 2 {
		t.Errorf("the probe's error logged %d times, want 2: %q", n, r.logs)
	}
}
