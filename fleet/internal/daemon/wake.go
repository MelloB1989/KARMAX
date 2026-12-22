package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Waking a stopped build host (a spot VM that stopped itself): a job that
// has a host it cannot reach asks EnsureHost, which runs the host's wake argv
// once per backoff window and polls until the host answers or wake_timeout.
const (
	wakePoll    = 10 * time.Second
	wakeBackoff = 2 * time.Minute
	wakeFails   = 3
	wakeRunMax  = 2 * time.Minute // one run of the wake argv
	wakeOutMax  = 4 << 10
)

// wakeState is the wake logic's state, per build host.
type wakeState struct {
	mu    sync.Mutex
	hosts map[string]*wakeHost
	wg    sync.WaitGroup

	// Tests replace these: the clock, the pause between polls, the docker
	// ping and the wake run.
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration)
	ping  func(ctx context.Context, host string) error
	run   func(ctx context.Context, argv []string) ([]byte, error)
}

type wakeHost struct {
	waking  bool      // an attempt is running
	since   time.Time // when it started
	last    time.Time // when the last attempt ended
	fails   int       // attempts in a row that did not bring the host up
	alerted bool
}

func (w *wakeState) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *wakeState) pause(ctx context.Context, d time.Duration) {
	if w.sleep != nil {
		w.sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// EnsureHost reports whether build host name answers. When it does not and
// the host has a wake argv, it starts a wake in the background (at most one at
// a time, and one per backoff window) and reports false: the caller keeps its
// job queued and asks again next tick. A host with no wake is just reported.
// One the probes found down twice in a row is woken without a ping first.
func (f *Fleet) EnsureHost(ctx context.Context, name string) bool {
	h, ok := f.cfg.BuildHosts[name]
	if !ok {
		return false
	}
	w := &f.wake
	if !(len(h.Wake) > 0 && f.sched.isStopped(name) && w.canWake(name)) && w.pingHost(ctx, h.Exec) == nil {
		w.mu.Lock()
		delete(w.hosts, name)
		w.mu.Unlock()
		return true
	}
	if len(h.Wake) == 0 {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hosts == nil {
		w.hosts = map[string]*wakeHost{}
	}
	s := w.hosts[name]
	if s == nil {
		s = &wakeHost{}
		w.hosts[name] = s
	}
	now := w.clock()
	if !s.canWake(now) {
		return false
	}
	s.waking, s.since = true, now
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		f.wakeHost(context.WithoutCancel(ctx), name, h.Wake, h.Exec, h.WakeTimeout, s)
	}()
	return false
}

func (s *wakeHost) canWake(now time.Time) bool {
	return !s.waking && (s.last.IsZero() || now.Sub(s.last) >= wakeBackoff)
}

// canWake reports whether a wake of build host name may start now.
func (w *wakeState) canWake(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.hosts[name]
	return s == nil || s.canWake(w.clock())
}

func (s *schedState) isStopped(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped[name]
}

// WakeNote is "waking build-1" while a wake of that host is under way, else "".
func (f *Fleet) WakeNote(name string) string {
	f.wake.mu.Lock()
	defer f.wake.mu.Unlock()
	if s := f.wake.hosts[name]; s != nil && s.waking {
		return "waking " + name
	}
	return ""
}

// wakeFailed reports whether build host name's last wake failed, and whether it is still in the backoff after it.
func (f *Fleet) wakeFailed(name string) (failed, backoff bool) {
	w := &f.wake
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.hosts[name]
	if s == nil || s.fails == 0 {
		return false, false
	}
	return true, !s.waking && w.clock().Sub(s.last) < wakeBackoff
}

// wakeHost runs one attempt: the argv, then polls until the host answers or timeout.
func (f *Fleet) wakeHost(ctx context.Context, name string, argv, dockerExec []string, timeout time.Duration, s *wakeHost) {
	w := &f.wake
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	start := w.clock()
	ok, why := f.wakeAttempt(ctx, name, argv, dockerExec, start, timeout)
	w.mu.Lock()
	s.waking, s.last = false, w.clock()
	if ok {
		s.fails, s.alerted = 0, false
		w.mu.Unlock()
		f.Log("build host %s is up", name)
		return
	}
	s.fails++
	tell := s.fails >= wakeFails && !s.alerted
	if tell {
		s.alerted = true
	}
	fails := s.fails
	w.mu.Unlock()
	f.Log("wake %s failed (%d in a row): %s", name, fails, why)
	if tell {
		f.alert(ctx, name, fmt.Sprintf("build host %s did not wake after %d tries (%s): jobs stay queued; check its wake command and the service account", name, fails, why))
	}
}

func (f *Fleet) wakeAttempt(ctx context.Context, name string, argv, dockerExec []string, start time.Time, timeout time.Duration) (bool, string) {
	w := &f.wake
	f.Log("waking build host %s", name)
	rctx, cancel := context.WithTimeout(ctx, wakeRunMax)
	out, err := w.runWake(rctx, argv)
	cancel()
	if o := strings.TrimSpace(string(out)); o != "" {
		f.Log("wake %s output: %s", name, clip(o, wakeOutMax))
	}
	if err != nil {
		return false, "the wake command failed: " + clip(err.Error(), 200)
	}
	for {
		if w.pingHost(ctx, dockerExec) == nil {
			return true, ""
		}
		if ctx.Err() != nil {
			return false, "stopped"
		}
		if w.clock().Sub(start) >= timeout {
			return false, fmt.Sprintf("no answer %s after the wake command", timeout)
		}
		w.pause(ctx, wakePoll)
	}
}

func (w *wakeState) pingHost(ctx context.Context, dockerExec []string) error {
	if w.ping != nil {
		return w.ping(ctx, strings.Join(dockerExec, " "))
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	args := append(append([]string{}, dockerExec[1:]...), "version", "--format", "{{.Server.Version}}")
	return exec.CommandContext(ctx, dockerExec[0], args...).Run()
}

func (w *wakeState) runWake(ctx context.Context, argv []string) ([]byte, error) {
	if w.run != nil {
		return w.run(ctx, argv)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = wakeEnv()
	cmd.WaitDelay = 2 * time.Second
	out := &capBuf{max: wakeOutMax}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	return bytes.Clone(out.b.Bytes()), err
}

// wakeEnv is PATH, HOME and gcloud's own CLOUDSDK_* settings, and nothing else of fleetd's environment.
func wakeEnv() []string {
	env := []string{"PATH=" + firstNonEmpty(os.Getenv("PATH"), "/usr/local/bin:/usr/bin:/bin"), "HOME=" + firstNonEmpty(os.Getenv("HOME"), "/nonexistent")}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CLOUDSDK_") {
			env = append(env, kv)
		}
	}
	return env
}
