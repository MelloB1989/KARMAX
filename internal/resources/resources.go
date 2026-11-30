// Package resources is what KARMAX knows about the machines it may use: its
// own host, the build host heavy work goes to, the fleet's and any spares.
//
// A Monitor probes each host on a schedule with a short timeout and keeps what
// it found — reachable or not and since when, cores, load, free memory and
// disk. Hosts are often offline; that is a state to report, never an error
// and never a page. A Watch looks after KARMAX's own disk, which has filled
// before and taken writes and logins down with it.
//
// Probes run through a Runner, so tests never reach a real host.
package resources

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Role is what a host is for.
type Role string

const (
	// RoleSelf is the machine KARMAX itself runs on. Nothing heavy runs here.
	RoleSelf Role = "self"
	// RoleBuild is where builds, test suites, renders and training go.
	RoleBuild Role = "build"
	// RoleFleet runs the operator's coding agents.
	RoleFleet Role = "fleet"
	// RoleSpare is a machine that is sometimes there to borrow.
	RoleSpare Role = "spare"
)

// ValidRole reports whether r is one of the roles above.
func ValidRole(r Role) bool {
	switch r {
	case RoleSelf, RoleBuild, RoleFleet, RoleSpare:
		return true
	}
	return false
}

// Host is one machine KARMAX may use.
type Host struct {
	Name string
	// SSH is how to reach it: an ssh destination ("user@host" or an alias in
	// ~/.ssh/config). Key authentication only. Empty for the self host, which
	// is probed in place.
	SSH   string
	Role  Role
	Notes string
}

// Local reports whether the host is probed on this machine rather than over
// ssh.
func (h Host) Local() bool { return h.Role == RoleSelf || strings.TrimSpace(h.SSH) == "" }

// Status is what the last probe of a host found.
type Status struct {
	Host Host
	// Checked is when the host was last probed; zero means never.
	Checked time.Time
	Up      bool
	// Since is when Up last changed (the first probe counts as a change).
	Since time.Time
	Cores int
	Load1 float64
	// MemFreeMB is memory available to new work; DiskFreeMB and DiskTotalMB
	// are for the filesystem holding the home directory.
	MemFreeMB   int64
	DiskFreeMB  int64
	DiskTotalMB int64
	// Err is why the last probe failed, in KARMAX's own words, for the status
	// tool. It is never shown as a fault: a host that is off is simply down.
	Err string
	// Detail is what the failed probe printed, for the daemon's log only: it
	// comes from the remote and is never shown to a model.
	Detail string
}

// DiskFreePct is the free share of the disk, or -1 when unknown.
func (s Status) DiskFreePct() float64 {
	if s.DiskTotalMB <= 0 {
		return -1
	}
	return float64(s.DiskFreeMB) * 100 / float64(s.DiskTotalMB)
}

// Runner runs a probe script on a host and returns what it printed.
type Runner interface {
	Run(ctx context.Context, h Host, script string) (string, error)
}

// RunnerFunc adapts a function to Runner.
type RunnerFunc func(ctx context.Context, h Host, script string) (string, error)

func (f RunnerFunc) Run(ctx context.Context, h Host, script string) (string, error) {
	return f(ctx, h, script)
}

// probeScript prints one "key value…" line per measurement. POSIX sh and the
// usual Linux files; a host without /proc still answers, with fewer numbers.
const probeScript = `echo "cores $(nproc 2>/dev/null || getconf _NPROCESSORS_ONLN 2>/dev/null)"
[ -r /proc/loadavg ] && echo "load $(cut -d' ' -f1 /proc/loadavg)"
[ -r /proc/meminfo ] && awk '/^MemAvailable:/ {print "memkb", $2}' /proc/meminfo
df -Pk "$HOME" 2>/dev/null | awk 'NR==2 {print "diskkb", $2, $4}'
`

// parseProbe fills s from the probe's output. Unknown or malformed lines are
// skipped: a partial answer is still an answer.
func parseProbe(out string, s *Status) {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "cores":
			s.Cores, _ = strconv.Atoi(f[1])
		case "load":
			s.Load1, _ = strconv.ParseFloat(f[1], 64)
		case "memkb":
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			s.MemFreeMB = kb / 1024
		case "diskkb":
			if len(f) >= 3 {
				total, _ := strconv.ParseInt(f[1], 10, 64)
				free, _ := strconv.ParseInt(f[2], 10, 64)
				s.DiskTotalMB, s.DiskFreeMB = total/1024, free/1024
			}
		}
	}
}

// Monitor probes hosts and keeps the latest status of each.
type Monitor struct {
	hosts   []Host
	run     Runner
	timeout time.Duration
	now     func() time.Time

	// staleAfter is how old a host's state may be before a line says so.
	staleAfter time.Duration

	mu     sync.RWMutex
	status map[string]Status
}

// DefaultStaleAfter is how old a host's state may be before its line gives
// its age.
const DefaultStaleAfter = 15 * time.Minute

// DefaultTimeout bounds one probe. Short on purpose: an offline host should
// cost a few seconds, not a stalled loop.
const DefaultTimeout = 10 * time.Second

// NewMonitor watches hosts through run. A zero timeout is DefaultTimeout.
//
// When no host has the self role, one is added under the name "self": the
// machine KARMAX runs on is always known.
func NewMonitor(hosts []Host, run Runner, timeout time.Duration) *Monitor {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	hs := append([]Host(nil), hosts...)
	if _, ok := selfOf(hs); !ok {
		hs = append([]Host{{Name: "self", Role: RoleSelf}}, hs...)
	}
	return &Monitor{hosts: hs, run: run, timeout: timeout, now: time.Now, staleAfter: DefaultStaleAfter, status: map[string]Status{}}
}

func selfOf(hs []Host) (Host, bool) {
	for _, h := range hs {
		if h.Role == RoleSelf {
			return h, true
		}
	}
	return Host{}, false
}

// SetStaleAfter sets how old a host's state may be before its line says so:
// a few probe intervals.
func (m *Monitor) SetStaleAfter(d time.Duration) {
	if d > 0 {
		m.staleAfter = d
	}
}

// Lines are Snapshot's lines, each marked with its age when it is stale.
func (m *Monitor) Lines() []string {
	now := m.now()
	var out []string
	for _, s := range m.Snapshot() {
		out = append(out, s.Host.Name+" ("+string(s.Host.Role)+"): "+m.describe(s, now))
	}
	return out
}

// Describe is a host's capacity, marked with its age when it is stale.
func (m *Monitor) Describe(s Status) string { return m.describe(s, m.now()) }

func (m *Monitor) describe(s Status, now time.Time) string {
	c := s.Capacity()
	if !s.Checked.IsZero() && now.Sub(s.Checked) > m.staleAfter {
		c += fmt.Sprintf(" (as of %s, %s ago)", s.Checked.Format("15:04"), roughAge(now.Sub(s.Checked)))
	}
	return c
}

func roughAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// classify describes a failed probe in KARMAX's own words. What ssh printed
// is the remote's to choose and never travels further than the logs.
func classify(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "no answer") || strings.Contains(msg, "timed out"):
		return "no answer in time"
	case strings.Contains(msg, "permission denied") || strings.Contains(msg, "host key"):
		return "ssh refused the login (key or host key)"
	case strings.Contains(msg, "could not resolve") || strings.Contains(msg, "name or service not known"):
		return "name does not resolve"
	case strings.Contains(msg, "no route") || strings.Contains(msg, "unreachable") || strings.Contains(msg, "connection refused"):
		return "unreachable"
	case strings.Contains(msg, "executable file not found"):
		return "ssh is not installed here"
	default:
		return "probe failed"
	}
}

// SetClock replaces the clock, for tests.
func (m *Monitor) SetClock(now func() time.Time) { m.now = now }

// Hosts are the hosts watched, self first as configured.
func (m *Monitor) Hosts() []Host { return append([]Host(nil), m.hosts...) }

// Tick probes every host at once and records what each said. It never fails:
// an unreachable host is recorded down. It returns the hosts whose up/down
// state changed.
func (m *Monitor) Tick(ctx context.Context) (changed []string) {
	type result struct {
		h   Host
		out string
		err error
	}
	results := make(chan result, len(m.hosts))
	for _, h := range m.hosts {
		go func(h Host) {
			pctx, cancel := context.WithTimeout(ctx, m.timeout)
			defer cancel()
			out, err := m.run.Run(pctx, h, probeScript)
			results <- result{h, out, err}
		}(h)
	}
	for range m.hosts {
		select {
		case r := <-results:
			if m.record(r.h, r.out, r.err) {
				changed = append(changed, r.h.Name)
			}
		case <-ctx.Done():
			// A runner that ignores its context must not hold the loop: what
			// answered is recorded, the rest keep their last state.
			sort.Strings(changed)
			return changed
		}
	}
	sort.Strings(changed)
	return changed
}

func (m *Monitor) record(h Host, out string, err error) bool {
	now := m.now()
	s := Status{Host: h, Checked: now, Up: err == nil}
	if err != nil {
		s.Err, s.Detail = classify(err), firstLine(err.Error())
	} else {
		parseProbe(out, &s)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, seen := m.status[h.Name]
	changed := !seen || prev.Up != s.Up
	if changed {
		s.Since = now
	} else {
		s.Since = prev.Since
		if !s.Up {
			// What it last reported is still the best guess at its size.
			s.Cores = prev.Cores
		}
	}
	m.status[h.Name] = s
	return changed && seen
}

// Snapshot is every host's latest status, in configured order. A host not yet
// probed has a zero Checked.
func (m *Monitor) Snapshot() []Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Status, 0, len(m.hosts))
	for _, h := range m.hosts {
		s, ok := m.status[h.Name]
		if !ok {
			s = Status{Host: h}
		}
		out = append(out, s)
	}
	return out
}

// Self is the status of the machine KARMAX runs on.
func (m *Monitor) Self() Status {
	for _, s := range m.Snapshot() {
		if s.Host.Role == RoleSelf {
			return s
		}
	}
	return Status{}
}

// Others is every host but self.
func (m *Monitor) Others() []Status {
	var out []Status
	for _, s := range m.Snapshot() {
		if s.Host.Role != RoleSelf {
			out = append(out, s)
		}
	}
	return out
}

// Capacity is a status's free capacity in a few words: "up 32 cores, load
// 1.2, 48 GB mem, 310 GB disk free", "down since 28 Nov 14:05", or "not
// checked yet".
func (s Status) Capacity() string {
	switch {
	case s.Checked.IsZero():
		return "not checked yet"
	case !s.Up:
		return "down since " + s.Since.Format("2 Jan 15:04")
	}
	var parts []string
	if s.Cores > 0 {
		parts = append(parts, fmt.Sprintf("%d cores", s.Cores))
	}
	parts = append(parts, fmt.Sprintf("load %.1f", s.Load1))
	if s.MemFreeMB > 0 {
		parts = append(parts, gb(s.MemFreeMB)+" mem")
	}
	if s.DiskTotalMB > 0 {
		parts = append(parts, fmt.Sprintf("%s disk (%.0f%%) free", gb(s.DiskFreeMB), s.DiskFreePct()))
	} else {
		parts[len(parts)-1] += " free"
	}
	return "up, " + strings.Join(parts, ", ")
}

// Line is the host in one line: "build-1 (build): up, 32 cores, …".
func (s Status) Line() string {
	return fmt.Sprintf("%s (%s): %s", s.Host.Name, s.Host.Role, s.Capacity())
}

func gb(mb int64) string {
	if mb < 1024 {
		return fmt.Sprintf("%d MB", mb)
	}
	return fmt.Sprintf("%.0f GB", float64(mb)/1024)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
