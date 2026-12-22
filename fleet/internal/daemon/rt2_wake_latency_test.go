package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// latencyClock is a fake clock that a blocking call moves to its own end:
// calls made at the same time end at the latest of them, as in parallel.
type latencyClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *latencyClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

// block is a call that started at start and takes d: the clock is at least start+d after it.
func (c *latencyClock) block(start time.Time, d time.Duration) {
	c.mu.Lock()
	if end := start.Add(d); end.After(c.now) {
		c.now = end
	}
	c.mu.Unlock()
}

// latencyHosts is fakeHosts whose probe takes time on the fake clock: a
// stopped host blocks until its context's deadline, an up one takes delay.
type latencyHosts struct {
	*fakeHosts
	clock   *latencyClock
	mu      sync.Mutex
	up      map[string]bool
	delay   map[string]time.Duration
	onProbe func() // run once, by the next probe, while it blocks
}

func (h *latencyHosts) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	start := h.clock.Now()
	h.mu.Lock()
	up, delay, hook := h.up[host.Name], h.delay[host.Name], h.onProbe
	h.onProbe = nil
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	limit := time.Hour
	if dl, ok := ctx.Deadline(); ok {
		limit = time.Until(dl).Round(time.Second)
	}
	if !up || delay > limit {
		h.clock.block(start, limit)
		return nil, context.DeadlineExceeded
	}
	h.clock.block(start, delay)
	return h.fakeHosts.Containers(ctx, host)
}

// latencyFleet is a fleet with stopped, wakeable build hosts on a fake clock;
// a wake records when it started and fails, a ping of a stopped host takes 15s.
func latencyFleet(t *testing.T, names ...string) (*Fleet, *latencyHosts, *latencyClock, func() map[string][]time.Time) {
	t.Helper()
	f, fh, _ := jobFleet(t, func(c *config.Config) {
		c.BuildHosts = map[string]config.BuildHost{}
		for _, n := range names {
			c.BuildHosts[n] = config.BuildHost{Exec: []string{"docker", "--context", n}, SSH: "fleetbuild@" + n,
				Capacity: config.Capacity{CPU: 8, MemGB: 16, DiskGB: 100}, JobRoot: "/var/tmp/fleet-jobs", CacheDir: "/var/cache/fleet-deps",
				Wake: []string{"fleet-gcp", "start", n}, WakeTimeout: time.Minute}
		}
		c.Compute.Every = 5 * time.Second
	})
	clock := &latencyClock{now: t0}
	hosts := &latencyHosts{fakeHosts: fh, clock: clock, up: map[string]bool{}, delay: map[string]time.Duration{}}
	f.sched.hosts = hosts
	f.sched.clock = clock.Now
	f.Log = func(string, ...any) {}
	var mu sync.Mutex
	wakes := map[string][]time.Time{}
	f.wake.now = clock.Now
	f.wake.sleep = func(context.Context, time.Duration) {}
	f.wake.ping = func(_ context.Context, exec string) error {
		name := exec[strings.LastIndex(exec, " ")+1:]
		hosts.mu.Lock()
		up := hosts.up[name]
		hosts.mu.Unlock()
		if up {
			return nil
		}
		clock.block(clock.Now(), 15*time.Second)
		return errors.New("Cannot connect to the Docker daemon")
	}
	f.wake.run = func(_ context.Context, argv []string) ([]byte, error) {
		mu.Lock()
		wakes[argv[2]] = append(wakes[argv[2]], clock.Now())
		mu.Unlock()
		return nil, errors.New("exit status 1")
	}
	t.Cleanup(f.wake.wg.Wait)
	return f, hosts, clock, func() map[string][]time.Time {
		f.wake.wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return copyMap(wakes)
	}
}

// Both hosts stopped, a job queued while a tick probes them: the wake starts within 30s of the enqueue.
func TestWakeLatencyAJobQueuedMidTickWakesAStoppedHostWithin30s(t *testing.T) {
	t.Parallel()
	f, hosts, clock, wakes := latencyFleet(t, "build-1", "build-2")
	f.tickJobs(context.Background(), clock.Now()) // fleetd's first look: both down
	clock.block(clock.Now(), time.Minute)
	var queued time.Time
	hosts.onProbe = func() {
		queued = clock.Now()
		if _, err := f.SubmitJob(context.Background(), fleetapi.JobRequest{From: "agent-03", Dir: "/work/wt/shop", Cmd: "make"}, queued); err != nil {
			t.Error(err)
		}
	}
	var first time.Time
	for end := clock.Now().Add(5 * time.Minute); clock.Now().Before(end) && first.IsZero(); {
		f.tickJobs(context.Background(), clock.Now())
		for _, ts := range wakes() {
			if len(ts) > 0 && (first.IsZero() || ts[0].Before(first)) {
				first = ts[0]
			}
		}
		clock.block(clock.Now(), time.Second)
	}
	if first.IsZero() {
		t.Fatal("no host was woken")
	}
	if d := first.Sub(queued); d > 30*time.Second {
		t.Fatalf("the wake started %s after the job was queued, want at most 30s", d)
	}
	n := 0
	for _, ts := range wakes() {
		n += len(ts)
	}
	if n != 1 {
		t.Fatalf("wakes = %v, want one", wakes())
	}
}

// One host stopped, one answering in 20s: the slow one takes the job and neither is woken.
func TestWakeLatencyASlowHostTakesTheJobAndIsNotWoken(t *testing.T) {
	t.Parallel()
	f, hosts, clock, wakes := latencyFleet(t, "build-1", "build-2")
	hosts.up["build-2"] = true
	f.tickJobs(context.Background(), clock.Now())
	clock.block(clock.Now(), time.Minute)
	hosts.mu.Lock()
	hosts.delay["build-2"] = 20 * time.Second
	hosts.mu.Unlock()
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, clock.Now())
	for range 3 {
		f.tickJobs(context.Background(), clock.Now())
		f.sched.wg.Wait()
		clock.block(clock.Now(), 10*time.Second)
	}
	if got := jobState(t, f, j.ID); got.Host != "build-2" || got.State != ledger.JobDone {
		t.Fatalf("the slow host did not take the job: %+v", got)
	}
	if w := wakes(); len(w) != 0 {
		t.Fatalf("woken: %v", w)
	}
}
