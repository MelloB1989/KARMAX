package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Limits caps the CPU and memory of every session the supervisor starts, so
// one session's build cannot starve the host KARMAX itself runs on.
//
// Applied with a transient systemd scope (systemd-run --user --scope) when
// one can be made; otherwise sessions run unlimited and the supervisor says
// so once.
type Limits struct {
	// CPUQuota is systemd's CPUQuota: "200%" is two cores' worth.
	CPUQuota string
	// MemoryMax is systemd's MemoryMax: "4G", "512M".
	MemoryMax string
}

// Empty reports whether no limit is set.
func (l Limits) Empty() bool {
	return strings.TrimSpace(l.CPUQuota) == "" && strings.TrimSpace(l.MemoryMax) == ""
}

// scopePrefix is the argv a session's command is run under to hold it to l.
func (l Limits) scopePrefix() []string {
	p := []string{"systemd-run", "--user", "--scope", "--quiet", "--collect"}
	if v := strings.TrimSpace(l.CPUQuota); v != "" {
		p = append(p, "-p", "CPUQuota="+v)
	}
	if v := strings.TrimSpace(l.MemoryMax); v != "" {
		p = append(p, "-p", "MemoryMax="+v)
	}
	return append(p, "--")
}

// ScopeCheck reports whether a limited scope can be made here; nil means yes.
type ScopeCheck func(ctx context.Context, prefix []string) error

// checkScope runs `true` under the prefix: the cheapest proof that a user
// systemd is there and will take the properties.
func checkScope(ctx context.Context, prefix []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append(append([]string(nil), prefix[1:]...), "true")
	out, err := exec.CommandContext(ctx, prefix[0], args...).CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return &scopeError{err: err, msg: msg}
		}
		return err
	}
	return nil
}

type scopeError struct {
	err error
	msg string
}

func (e *scopeError) Error() string { return e.err.Error() + ": " + e.msg }

// scopeRetry is how long sessions run unlimited after the scope could not be
// made, before it is tried again: a check that timed out on a loaded boot, or
// a systemd-run that failed when a session started.
var scopeRetry = 10 * time.Minute

// scopeSettle is how long a scoped spawn must stay up to count as started.
// A systemd-run that cannot make the scope exits at once; waiting this long
// on a scoped spawn only is what lets the session fall back instead of
// failing every turn.
var scopeSettle = 300 * time.Millisecond

// limiter decides, spawn by spawn, whether a session runs under the scope.
type limiter struct {
	limits Limits
	check  ScopeCheck
	log    Logger

	mu      sync.Mutex
	ok      bool      // the check passed
	retryAt time.Time // not before this, after a failure
}

func newLimiter(l Limits, check ScopeCheck, log Logger) *limiter {
	if l.Empty() {
		return nil
	}
	if check == nil {
		check = defaultScopeCheck
	}
	if check == nil {
		// No check to run (tests): the scope is taken as unavailable.
		check = func(context.Context, []string) error { return errNoScopeCheck }
	}
	lm := &limiter{limits: l, check: check, log: log}
	lm.tryLocked(time.Now())
	return lm
}

// tryLocked runs the check; the caller holds mu, or is the constructor.
func (lm *limiter) tryLocked(now time.Time) {
	if err := lm.check(context.Background(), lm.limits.scopePrefix()); err != nil {
		lm.ok, lm.retryAt = false, now.Add(scopeRetry)
		if lm.log != nil {
			lm.log.Warn("harness: session CPU/memory limits are set but cannot be applied now; sessions run unlimited until a retry",
				"cpu_quota", lm.limits.CPUQuota, "memory_max", lm.limits.MemoryMax, "retry_in", scopeRetry.String(), "err", err.Error())
		}
		return
	}
	lm.ok = true
	if lm.log != nil {
		lm.log.Info("harness: sessions run under limits", "cpu_quota", lm.limits.CPUQuota, "memory_max", lm.limits.MemoryMax)
	}
}

// prefix is the scope prefix for a spawn now, or nil to run unlimited.
func (lm *limiter) prefix(now time.Time) []string {
	if lm == nil {
		return nil
	}
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if now.Before(lm.retryAt) {
		return nil
	}
	if !lm.ok {
		lm.tryLocked(now)
		if !lm.ok {
			return nil
		}
	}
	return lm.limits.scopePrefix()
}

// failed takes the scope out of use for a while after a scoped spawn died at
// once, saying why in systemd-run's own words.
func (lm *limiter) failed(now time.Time, stderr string) {
	if lm == nil {
		return
	}
	lm.mu.Lock()
	lm.ok, lm.retryAt = false, now.Add(scopeRetry)
	lm.mu.Unlock()
	if lm.log != nil {
		lm.log.Warn("harness: a session could not start under its CPU/memory scope; it runs unlimited, and the scope is not tried again for a while",
			"retry_in", scopeRetry.String(), "stderr", strings.TrimSpace(stderr))
	}
}

// withUnit names the scope's unit, so the session's whole cgroup can be
// stopped by name.
func withUnit(prefix []string, unit string) []string {
	out := make([]string, 0, len(prefix)+1)
	for _, p := range prefix {
		if p == "--" {
			out = append(out, "--unit="+unit)
		}
		out = append(out, p)
	}
	return out
}

// unitName is a scope unit for one spawn of a session: the supervisor's
// prefix, the key and session id made safe for a unit name, and the spawn's
// number. Unique per spawn: a resumed session's old scope may still be loaded
// (a process it started is still running), and systemd refuses a name in use.
func unitName(prefix, key, id string, seq uint64) string {
	k := sanitize(key)
	if len(k) > 40 {
		k = k[:40]
	}
	if len(id) > 8 {
		id = id[:8]
	}
	return fmt.Sprintf("%s%s-%s-%d.scope", prefix, k, sanitize(id), seq)
}

// scopeFailure reports whether a dead session's stderr is systemd-run's:
// the scope, not the CLI, is what failed.
func scopeFailure(stderr string) bool {
	l := strings.ToLower(stderr)
	return strings.Contains(l, "transient scope") || strings.Contains(l, "systemd-run") ||
		strings.Contains(l, "failed to connect to bus") || strings.Contains(l, "failed to create bus") ||
		strings.Contains(l, "scope bus") || strings.Contains(l, "local transport")
}

// scopeUnavailable reports whether a scope failure is the mechanism's — no
// user systemd, no bus, no permission — rather than about one unit, such as a
// name still loaded. Only the former sets the scope aside for every session.
func scopeUnavailable(stderr string) bool {
	l := strings.ToLower(stderr)
	for _, oneUnit := range []string{"already loaded", "already exists", "fragment file", "invalid unit name"} {
		if strings.Contains(l, oneUnit) {
			return false
		}
	}
	return true
}

// UnitPrefixFor is the start of every unit name an instance makes, from what
// makes the instance unique — its data directory and install id — so one
// instance's reap never matches another's scopes.
func UnitPrefixFor(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(filepath.Clean(p)))
		h.Write([]byte{0})
	}
	return "karmax-" + hex.EncodeToString(h.Sum(nil)[:6]) + "-"
}

// validUnitPrefix reports whether p has the shape UnitPrefixFor makes, so a
// recorded prefix can never widen a reap past this instance's own units.
func validUnitPrefix(p string) bool {
	h, ok := strings.CutPrefix(p, "karmax-")
	if !ok || !strings.HasSuffix(h, "-") {
		return false
	}
	h = strings.TrimSuffix(h, "-")
	if len(h) != 12 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

// Systemctl runs `systemctl --user` with args. The default gives it ten
// seconds.
type Systemctl func(args ...string) error

// defaultSystemctl and defaultScopeCheck are what a supervisor uses when its
// Config names none. Package variables so the tests can make both fakes for
// every supervisor at once (main_test.go).
var (
	defaultSystemctl  Systemctl  = runSystemctl
	defaultScopeCheck ScopeCheck = checkScope
)

var errNoScopeCheck = errors.New("no scope check available")

func runSystemctl(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).Run()
}

// stopUnits kills what is left in the named units (globs allowed) and stops
// them. A scoped session's processes are outside the daemon's cgroup, so
// nothing else ends the ones that left its process group.
func stopUnits(ctl Systemctl, units ...string) {
	if ctl == nil || len(units) == 0 {
		return
	}
	_ = ctl(append([]string{"kill", "--signal=SIGKILL"}, units...)...)
	_ = ctl(append([]string{"stop", "--no-block"}, units...)...)
}

// tailBuffer keeps the last bytes written to it: a session's stderr, for
// saying why it died.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const tailMax = 4096

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailMax {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-tailMax:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// wrapArgv runs name/argv under prefix, when there is one.
func wrapArgv(prefix []string, name string, argv []string) (string, []string) {
	if len(prefix) == 0 {
		return name, argv
	}
	out := make([]string, 0, len(prefix)+len(argv))
	out = append(out, prefix[1:]...)
	out = append(out, name)
	return prefix[0], append(out, argv...)
}

// withGuard appends the supervisor's standing guard to a session's system
// prompt. Fixed text, so it never makes a live session look changed.
func withGuard(prompt, guard string) string {
	guard = strings.TrimSpace(guard)
	if guard == "" || strings.Contains(prompt, guard) {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		return guard
	}
	return prompt + "\n\n" + guard
}
