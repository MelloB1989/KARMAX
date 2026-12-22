package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

// wakeRig is a fake build host, unreachable until its wake command flips it,
// on a clock that only the poll pauses advance.
type wakeRig struct {
	f      *Fleet
	n      *notifier
	mu     sync.Mutex
	t      time.Time
	up     bool
	wakes  int
	pings  int
	flipOn int // the wake that brings the host up; 0 never
	fail   bool
}

func newWakeRig(t *testing.T, wake []string, timeout time.Duration) *wakeRig {
	t.Helper()
	f, _, _ := newFleet(t)
	r := &wakeRig{f: f, n: &notifier{}, t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	f.notify = r.n
	f.cfg.BuildHosts = map[string]config.BuildHost{"build-1": {
		Exec: []string{"docker", "--context", "build-1"}, Wake: wake, WakeTimeout: timeout,
	}}
	f.wake.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.t }
	f.wake.sleep = func(_ context.Context, d time.Duration) { r.advance(d) }
	f.wake.ping = func(context.Context, string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.pings++
		if r.up {
			return nil
		}
		return errors.New("connection refused")
	}
	f.wake.run = func(context.Context, []string) ([]byte, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.wakes++
		if r.wakes == r.flipOn {
			r.up = true
		}
		if r.fail {
			return []byte("ERROR: permission denied"), errors.New("exit status 1")
		}
		return nil, nil
	}
	return r
}

func (r *wakeRig) advance(d time.Duration) { r.mu.Lock(); r.t = r.t.Add(d); r.mu.Unlock() }

func (r *wakeRig) ensure() bool {
	ok := r.f.EnsureHost(context.Background(), "build-1")
	r.f.wake.wg.Wait()
	return ok
}

func (r *wakeRig) count() (wakes, pings int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wakes, r.pings
}

var gcloudStart = []string{"gcloud", "compute", "instances", "start", "build-1", "--quiet"}

func TestWakeBringsHostUp(t *testing.T) {
	t.Parallel()
	r := newWakeRig(t, gcloudStart, 0)
	r.flipOn = 1
	if r.f.EnsureHost(context.Background(), "build-1") {
		t.Fatal("an unreachable host reported up")
	}
	r.f.wake.wg.Wait()
	if !r.ensure() {
		t.Fatal("the host did not come up after the wake")
	}
	if w, _ := r.count(); w != 1 {
		t.Fatalf("wakes = %d, want 1", w)
	}
	if n := r.f.WakeNote("build-1"); n != "" {
		t.Fatalf("note after wake = %q", n)
	}
}

func TestWakeNoteWhileWaking(t *testing.T) {
	t.Parallel()
	r := newWakeRig(t, gcloudStart, 0)
	hold := make(chan struct{})
	r.f.wake.run = func(ctx context.Context, _ []string) ([]byte, error) { <-hold; return nil, nil }
	r.f.EnsureHost(context.Background(), "build-1")
	if n := r.f.WakeNote("build-1"); n != "waking build-1" {
		t.Fatalf("note = %q", n)
	}
	if r.f.EnsureHost(context.Background(), "build-1") {
		t.Fatal("reported up")
	}
	close(hold)
	r.f.wake.wg.Wait()
}

func TestWakeRunsRealArgv(t *testing.T) {
	t.Parallel()
	flag := filepath.Join(t.TempDir(), "up")
	r := newWakeRig(t, []string{"touch", flag}, 0)
	r.f.wake.run = nil
	r.f.wake.ping = func(context.Context, string) error { _, err := os.Stat(flag); return err }
	if r.ensure() {
		t.Fatal("up before the wake")
	}
	if !r.ensure() {
		t.Fatal("the wake command did not flip the host")
	}
}

func TestWakeBackoff(t *testing.T) {
	t.Parallel()
	r := newWakeRig(t, gcloudStart, time.Minute)
	r.fail = true
	r.ensure()
	r.ensure()
	if w, _ := r.count(); w != 1 {
		t.Fatalf("wakes inside the backoff = %d, want 1", w)
	}
	r.advance(wakeBackoff - time.Second)
	r.ensure()
	if w, _ := r.count(); w != 1 {
		t.Fatalf("wakes just before the backoff ends = %d, want 1", w)
	}
	r.advance(2 * time.Second)
	r.ensure()
	if w, _ := r.count(); w != 2 {
		t.Fatalf("wakes after the backoff = %d, want 2", w)
	}
}

func TestWakeTimeout(t *testing.T) {
	t.Parallel()
	r := newWakeRig(t, gcloudStart, 55*time.Second)
	start := r.t
	if r.ensure() {
		t.Fatal("up")
	}
	// Polls every wakePoll until the timeout, then stops.
	if got := r.t.Sub(start); got < 55*time.Second || got >= 55*time.Second+wakePoll {
		t.Fatalf("polled for %s, want about 55s", got)
	}
	if note := r.f.WakeNote("build-1"); note != "" {
		t.Fatalf("still %q after the timeout", note)
	}
	_, pings := r.count()
	r.ensure()
	if w, p := r.count(); w != 1 || p != pings+1 {
		t.Fatalf("after the timeout, inside the backoff: wakes %d pings %d (was %d)", w, p, pings)
	}
}

func TestWakeAlertsOnceAfterThreeFailures(t *testing.T) {
	t.Parallel()
	r := newWakeRig(t, gcloudStart, time.Minute)
	r.fail = true
	for i := 1; i <= 5; i++ {
		r.ensure()
		r.n.mu.Lock()
		got := len(r.n.alerts)
		r.n.mu.Unlock()
		want := 0
		if i >= wakeFails {
			want = 1
		}
		if got != want {
			t.Fatalf("after %d failed wakes: %d alerts, want %d", i, got, want)
		}
		r.advance(wakeBackoff)
	}
	if a := r.n.alerts[0]; !strings.Contains(a, "build-1") || strings.Contains(a, "ERROR") {
		t.Fatalf("alert = %q", a)
	}
	// A host that comes up resets the count: it alerts again after three more.
	r.fail, r.up = false, true
	if !r.ensure() {
		t.Fatal("host should answer")
	}
	r.mu.Lock()
	r.up, r.fail = false, true
	r.mu.Unlock()
	for i := 0; i < wakeFails; i++ {
		r.ensure()
		r.advance(wakeBackoff)
	}
	if len(r.n.alerts) != 2 {
		t.Fatalf("alerts = %d, want 2", len(r.n.alerts))
	}
}

func TestNoWakeKeepsToday(t *testing.T) {
	t.Parallel()
	r := newWakeRig(t, nil, 0)
	if r.ensure() {
		t.Fatal("up")
	}
	if w, _ := r.count(); w != 0 {
		t.Fatalf("ran %d wakes with none configured", w)
	}
	if n := r.f.WakeNote("build-1"); n != "" {
		t.Fatalf("note = %q", n)
	}
	r.mu.Lock()
	r.up = true
	r.mu.Unlock()
	if !r.ensure() {
		t.Fatal("a reachable host is not up")
	}
	if r.f.EnsureHost(context.Background(), "nope") {
		t.Fatal("an unknown host is up")
	}
}

func TestWakeEnvIsScrubbed(t *testing.T) {
	// Not parallel: t.Setenv.
	t.Setenv("CLOUDSDK_CORE_PROJECT", "example-proj")
	t.Setenv("FLEET_TOKEN", "x")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "x")
	for _, kv := range wakeEnv() {
		k, _, _ := strings.Cut(kv, "=")
		if k != "PATH" && k != "HOME" && !strings.HasPrefix(k, "CLOUDSDK_") {
			t.Fatalf("env carries %s", k)
		}
	}
	if !strings.Contains(strings.Join(wakeEnv(), "\n"), "CLOUDSDK_CORE_PROJECT=example-proj") {
		t.Fatal("CLOUDSDK_ not passed")
	}
}
