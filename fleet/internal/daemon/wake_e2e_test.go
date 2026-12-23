package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// wakeE2EScript is a fake fleet-gcp start: it records its args and env, waits
// while hold-<host> exists (30 s or so at most), then brings the host up (up-<host>) unless
// stuck-<host> (exits 0, never answers) or fail-<host> (exits 1) exists.
const wakeE2EScript = `#!/bin/sh
d=%q
h=$2
env >"$d/env-$h"
printf '%%s\n' "$*" >>"$d/calls"
n=0; while [ -e "$d/hold-$h" ] && [ $n -lt 3000 ]; do sleep 0.01; n=$((n+1)); done
echo "fleet-gcp: no capacity for e2-standard-8 in us-central1-a" >&2
if [ -e "$d/fail-$h" ]; then echo "ERROR: (gcloud.compute.instances.start) PERMISSION_DENIED" >&2; exit 1; fi
[ -e "$d/stuck-$h" ] || touch "$d/up-$h"
echo "fleet-gcp: $h started on e2-standard-4"
`

// wakeE2E is a fleet whose build hosts are stopped spot hosts: each answers
// docker (Containers and the wake ping) only once its up-<host> file exists.
type wakeE2E struct {
	f     *Fleet
	hosts *fakeHosts
	n     *notifier
	dir   string
	mu    sync.Mutex
	clock time.Time // the wake logic's clock: only poll pauses and advance move it
	logs  []string
}

// e2eHosts is fakeHosts with each host up or down by its up-<host> file.
type e2eHosts struct {
	*fakeHosts
	r *wakeE2E
}

func (h e2eHosts) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if !h.r.isUp(host.Name) {
		return nil, errors.New("build host does not answer")
	}
	return h.fakeHosts.Containers(ctx, host)
}

func newWakeE2E(t *testing.T, timeout time.Duration, names ...string) *wakeE2E {
	t.Helper()
	r := &wakeE2E{n: &notifier{}, dir: t.TempDir(), clock: t0}
	script := filepath.Join(r.dir, "fleet-gcp")
	testexec.WriteScript(t, script, fmt.Sprintf(wakeE2EScript, r.dir))
	f, hosts, _ := jobFleet(t, func(c *config.Config) {
		c.BuildHosts = map[string]config.BuildHost{}
		for _, n := range names {
			c.BuildHosts[n] = config.BuildHost{Exec: []string{"docker", "--context", n}, SSH: "fleetbuild@" + n,
				Capacity: config.Capacity{CPU: 8, MemGB: 16, DiskGB: 100}, JobRoot: "/var/tmp/fleet-jobs", CacheDir: "/var/cache/fleet-deps",
				Wake: []string{script, "start", n, "--zone", "us-central1-a"}, WakeTimeout: timeout}
		}
	})
	r.f, r.hosts = f, hosts
	f.notify = r.n
	f.sched.hosts = e2eHosts{hosts, r}
	f.Log = func(format string, args ...any) {
		r.mu.Lock()
		r.logs = append(r.logs, fmt.Sprintf(format, args...))
		r.mu.Unlock()
	}
	f.wake.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.clock }
	f.wake.sleep = func(_ context.Context, d time.Duration) { r.advance(d) }
	f.wake.ping = func(_ context.Context, exec string) error {
		if r.isUp(exec[strings.LastIndex(exec, " ")+1:]) {
			return nil
		}
		return errors.New("Cannot connect to the Docker daemon")
	}
	// Wakes still running when the test ends are let go and waited for.
	t.Cleanup(func() {
		for _, n := range names {
			os.Remove(filepath.Join(r.dir, "hold-"+n))
		}
		f.wake.wg.Wait()
	})
	return r
}

func (r *wakeE2E) advance(d time.Duration) { r.mu.Lock(); r.clock = r.clock.Add(d); r.mu.Unlock() }

func (r *wakeE2E) isUp(name string) bool {
	_, err := os.Stat(filepath.Join(r.dir, "up-"+name))
	return err == nil
}

func (r *wakeE2E) mark(t *testing.T, what, host string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, what+"-"+host), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r *wakeE2E) unmark(t *testing.T, what, host string) {
	t.Helper()
	if err := os.Remove(filepath.Join(r.dir, what+"-"+host)); err != nil {
		t.Fatal(err)
	}
}

// calls is each wake run's args, in order.
func (r *wakeE2E) calls() []string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "calls"))
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (r *wakeE2E) wakesOf(host string) int {
	n := 0
	for _, c := range r.calls() {
		if strings.HasPrefix(c, "start "+host+" ") {
			n++
		}
	}
	return n
}

func (r *wakeE2E) logged(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func (r *wakeE2E) wakeAlerts() []string {
	r.n.mu.Lock()
	defer r.n.mu.Unlock()
	var out []string
	for _, a := range r.n.alerts {
		if strings.Contains(a, "did not wake") {
			out = append(out, a)
		}
	}
	return out
}

// settle waits for host's wake to end, others may still run.
func (r *wakeE2E) settle(t *testing.T, host string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); r.f.WakeNote(host) != ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the wake of %s did not end", host)
		}
	}
}

// One stopped host, one queued job: the wake runs once, the host answers, the job runs there.
func TestWakeE2EStoppedHostIsWokenAndTakesTheJob(t *testing.T) {
	t.Parallel()
	r := newWakeE2E(t, time.Minute, "build-1")
	f := r.f
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("placed before the host answered: %+v", got)
	}
	f.wake.wg.Wait()
	if c := r.calls(); len(c) != 1 || c[0] != "start build-1 --zone us-central1-a" {
		t.Fatalf("wake runs = %q", c)
	}
	if !r.isUp("build-1") {
		t.Fatal("the wake did not bring build-1 up")
	}
	for _, want := range []string{"wake build-1 output: fleet-gcp: no capacity for e2-standard-8", "build-1 started on e2-standard-4", "build host build-1 is up"} {
		if !r.logged(want) {
			t.Errorf("no %q in the log: %q", want, r.logs)
		}
	}
	f.tickJobs(context.Background(), t0.Add(10*time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.Host != "build-1" || got.State != ledger.JobDone {
		t.Fatalf("after build-1 answered: %+v", got)
	}
	if n := len(r.calls()); n != 1 {
		t.Errorf("wake ran %d times, want 1", n)
	}
	if r.hosts.did("start "+j.ID) != 1 {
		t.Errorf("job not started on the host: %v", r.hosts.calls)
	}
}

// Two stopped hosts: each is woken at most once at a time, and a job goes to
// the host that answers first.
func TestWakeE2ETwoHostsOneWakeEachFirstUpTakesTheJob(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first string // the host released (answers) first
	}{
		{"build-2 answers first", "build-2"},
		{"build-1 answers first", "build-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWakeE2E(t, time.Minute, "build-1", "build-2")
			f := r.f
			second := map[string]string{"build-1": "build-2", "build-2": "build-1"}[tc.first]
			r.hosts.hold = make(chan struct{}) // a placed job keeps its host full
			defer func() { close(r.hosts.hold); f.sched.wg.Wait() }()
			r.mark(t, "hold", "build-1")
			r.mark(t, "hold", "build-2")
			// Each job takes a whole host, so the plan wakes both.
			a := submit(t, f, fleetapi.JobRequest{Cmd: "make a", CPU: 8, MemGB: 16}, t0)
			b := submit(t, f, fleetapi.JobRequest{Cmd: "make b", CPU: 8, MemGB: 16}, t0)
			now := t0
			tick := func() { now = now.Add(10 * time.Second); f.tickJobs(context.Background(), now) }
			tick()
			if f.WakeNote("build-1") == "" || f.WakeNote("build-2") == "" {
				t.Fatalf("not both waking: %q %q", f.WakeNote("build-1"), f.WakeNote("build-2"))
			}
			// Ticks while both wakes run start no second wake of either.
			for i := 0; i < 3; i++ {
				tick()
			}
			for end := time.Now().Add(10 * time.Second); len(r.calls()) < 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			}
			if r.wakesOf("build-1") != 1 || r.wakesOf("build-2") != 1 {
				t.Fatalf("wake runs while waking = %q", r.calls())
			}

			r.unmark(t, "hold", tc.first)
			r.settle(t, tc.first)
			tick()
			ja, jb := jobState(t, f, a.ID), jobState(t, f, b.ID)
			on, queued := ja, jb
			if ja.State == ledger.JobQueued {
				on, queued = jb, ja
			}
			if on.Host != tc.first || on.State == ledger.JobQueued || queued.State != ledger.JobQueued {
				t.Fatalf("with only %s up: %s %s@%s, %s %s@%s", tc.first, ja.ID, ja.State, ja.Host, jb.ID, jb.State, jb.Host)
			}
			if f.WakeNote(second) == "" {
				t.Errorf("%s stopped waking", second)
			}

			r.unmark(t, "hold", second)
			r.settle(t, second)
			tick()
			if got := jobState(t, f, queued.ID); got.Host != second || got.State == ledger.JobQueued {
				t.Fatalf("after %s answered: %+v", second, got)
			}
			if r.wakesOf("build-1") != 1 || r.wakesOf("build-2") != 1 {
				t.Errorf("wake runs = %q, want one each", r.calls())
			}
		})
	}
}

// One job, two stopped hosts: only the host the plan picks is woken, not both.
func TestWakeE2EOneJobWakesOneHost(t *testing.T) {
	t.Parallel()
	r := newWakeE2E(t, time.Minute, "build-1", "build-2")
	f := r.f
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.wake.wg.Wait()
	if c := r.calls(); len(c) != 1 {
		t.Fatalf("wake runs = %q, want one", c)
	}
	host := strings.Fields(r.calls()[0])[1]
	f.tickJobs(context.Background(), t0.Add(10*time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.Host != host || got.State != ledger.JobDone {
		t.Fatalf("job %+v, woke %s", got, host)
	}
}

// One job, two stopped hosts, the picked one never wakes: the next tick wakes
// the other, the job runs there, and the failed host is not tried again meanwhile.
func TestWakeE2EFailedHostFallsBackToAnother(t *testing.T) {
	t.Parallel()
	for _, mark := range []string{"stuck", "fail"} {
		t.Run(mark, func(t *testing.T) {
			r := newWakeE2E(t, 30*time.Second, "build-1", "build-2")
			f := r.f
			r.mark(t, mark, "build-1")
			j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
			now := t0
			for i := 0; i < 4; i++ {
				now = now.Add(10 * time.Second)
				f.tickJobs(context.Background(), now)
				f.wake.wg.Wait()
				r.advance(wakeBackoff)
			}
			f.sched.wg.Wait()
			if got := jobState(t, f, j.ID); got.Host != "build-2" || got.State != ledger.JobDone {
				t.Fatalf("job %+v, wake runs %q", got, r.calls())
			}
			if r.wakesOf("build-1") != 1 || r.wakesOf("build-2") != 1 {
				t.Errorf("wake runs %q: want build-1 once, then build-2 once", r.calls())
			}
			if a := r.wakeAlerts(); len(a) != 0 {
				t.Errorf("alerts %q", a)
			}
		})
	}
}

// Both hosts' wakes fail: the job stays queued, each host is retried at most
// once per backoff window, and each is alerted on once.
func TestWakeE2EBothHostsFailOneAlertEachNoLoop(t *testing.T) {
	t.Parallel()
	r := newWakeE2E(t, 30*time.Second, "build-1", "build-2")
	f := r.f
	r.mark(t, "stuck", "build-1")
	r.mark(t, "fail", "build-2")
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	now := t0
	const windows = 8
	for w := 0; w < windows; w++ {
		// Many ticks inside one backoff window.
		for k := 0; k < 5; k++ {
			now = now.Add(10 * time.Second)
			f.tickJobs(context.Background(), now)
			f.wake.wg.Wait()
		}
		r.advance(wakeBackoff)
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("job left the queue: %+v", got)
	}
	for _, h := range []string{"build-1", "build-2"} {
		if n := r.wakesOf(h); n < wakeFails || n > windows {
			t.Errorf("%s woken %d times in %d backoff windows: %q", h, n, windows, r.calls())
		}
	}
	a := r.wakeAlerts()
	if len(a) != 2 || !strings.Contains(strings.Join(a, "\n"), "build-1") || !strings.Contains(strings.Join(a, "\n"), "build-2") {
		t.Errorf("alerts %q, want one for each host", a)
	}
}

// A wake that does not bring the host up: no answer within wake_timeout, then
// backoff, and after wakeFails failures in a row one alert, not one per failure.
func TestWakeE2EFailingWakeBacksOffAndAlertsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mark, why string
	}{
		{"exits 0, never answers", "stuck", "no answer 30s after the wake command"},
		{"exits 1", "fail", "the wake command failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWakeE2E(t, 30*time.Second, "build-1")
			f := r.f
			r.mark(t, tc.mark, "build-1")
			j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
			now := t0
			tick := func() {
				now = now.Add(10 * time.Second)
				f.tickJobs(context.Background(), now)
				f.wake.wg.Wait()
			}
			for i := 1; i <= wakeFails+2; i++ {
				start := r.f.wake.now()
				tick()
				if tc.mark == "stuck" {
					// It polled until wake_timeout, no further.
					if d := r.f.wake.now().Sub(start); d < 30*time.Second || d >= 30*time.Second+wakePoll {
						t.Fatalf("attempt %d waited %s for an answer, want about 30s", i, d)
					}
				}
				if n := len(r.calls()); n != i {
					t.Fatalf("after attempt %d: %d wake runs", i, n)
				}
				// Inside the backoff the next ticks run no wake.
				tick()
				r.advance(wakeBackoff - 2*time.Second)
				tick()
				if n := len(r.calls()); n != i {
					t.Fatalf("inside the backoff after attempt %d: %d wake runs", i, n)
				}
				want := 0
				if i >= wakeFails {
					want = 1
				}
				if got := r.wakeAlerts(); len(got) != want {
					t.Fatalf("after %d failed wakes: alerts %q, want %d", i, got, want)
				}
				if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
					t.Fatalf("job left the queue: %+v", got)
				}
				r.advance(2 * time.Second)
			}
			a := r.wakeAlerts()[0]
			if !strings.Contains(a, "build-1") || !strings.Contains(a, tc.why) || strings.Contains(a, "PERMISSION_DENIED") {
				t.Errorf("alert = %q", a)
			}
			if !r.logged("wake build-1 failed (3 in a row): " + tc.why) {
				t.Errorf("no failure log: %q", r.logs)
			}
		})
	}
}

// The wake runs with PATH, HOME and CLOUDSDK_* only: none of fleetd's tokens.
func TestWakeE2EEnvCarriesOnlyPathHomeAndCloudsdk(t *testing.T) {
	// Not parallel: t.Setenv.
	secrets := map[string]string{
		"FLEET_TOKEN":           "fleet-tok-0000000000",
		"FLEET_OPERATOR_TOKEN":  "op-tok-1111111111",
		"KARMAX_TOKEN":          "karmax-tok-2222222222",
		"AWS_SECRET_ACCESS_KEY": "aws-key-3333333333",
		"GITHUB_TOKEN":          "gh-tok-4444444444",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("CLOUDSDK_CORE_PROJECT", "example-proj")
	t.Setenv("CLOUDSDK_COMPUTE_ZONE", "us-central1-a")
	t.Setenv("HOME", "/home/op")
	r := newWakeE2E(t, time.Minute, "build-1")
	submit(t, r.f, fleetapi.JobRequest{Cmd: "make"}, t0)
	r.f.tickJobs(context.Background(), t0.Add(time.Second))
	r.f.wake.wg.Wait()
	b, err := os.ReadFile(filepath.Join(r.dir, "env-build-1"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	for k := range got {
		// PWD is set by the script's own shell.
		if k != "PATH" && k != "HOME" && k != "PWD" && !strings.HasPrefix(k, "CLOUDSDK_") {
			t.Errorf("the wake's env carries %s", k)
		}
	}
	for k, v := range map[string]string{"PATH": os.Getenv("PATH"), "HOME": "/home/op", "CLOUDSDK_CORE_PROJECT": "example-proj", "CLOUDSDK_COMPUTE_ZONE": "us-central1-a"} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for k, v := range secrets {
		if strings.Contains(string(b), v) {
			t.Errorf("the value of %s reached the wake", k)
		}
	}
}
