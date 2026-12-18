// Package harnessgate decides, in exclusive mode, what a turn the harness
// could not take does next: wait for the harness, or — only after the harness
// has been out for a configured stretch — run on the metered API.
//
// It is the outage's memory. The harness itself only knows about the turn in
// front of it; the gate knows when the outage began, whether anyone has been
// told, whether the fallback is engaged and how many turns it has served, and
// says each of those things exactly once per change of state.
package harnessgate

import (
	"fmt"
	"sync"
	"time"
)

// NoticeKind names a change of state worth telling the operators about.
type NoticeKind string

const (
	// NoticeOutage: the harness has been unavailable for AlertAfter.
	NoticeOutage NoticeKind = "outage"
	// NoticeFallback: agent turns now run on the metered API.
	NoticeFallback NoticeKind = "fallback"
	// NoticeRecovered: the harness answered again after an announced outage.
	NoticeRecovered NoticeKind = "recovered"
)

// Notice is one change of state, already worded.
type Notice struct {
	Kind  NoticeKind
	Title string
	Text  string
	// Since is when the outage began; Duration how long it lasted (recovery
	// only); APITurns how many turns the API served during it.
	Since    time.Time
	Duration time.Duration
	APITurns int
	Waiting  int
	Reason   string
}

// Config is the gate's policy.
type Config struct {
	// FallbackAfter is how long an unbroken outage lasts before turns may
	// run on the API. Zero means never.
	FallbackAfter time.Duration
	// AlertAfter is how long an outage lasts before it is announced.
	// Zero defaults to ten minutes.
	AlertAfter time.Duration
	// HaveFallback reports whether an API fallback exists at all (a key is
	// configured). Without one the gate only ever parks.
	HaveFallback bool
	// RetryEvery is how soon a parked turn is retried when nothing better
	// is known (default 2m).
	RetryEvery time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Notify hears each change of state, once. Called without the gate's
	// lock held, on the caller's goroutine.
	Notify func(Notice)
	// Location formats times in notices (default local).
	Location *time.Location
}

// Verdict is what to do with a turn the harness did not take.
type Verdict struct {
	// UseAPI: run this turn on the metered fallback.
	UseAPI bool
	// RetryAt: otherwise, park the turn until then.
	RetryAt time.Time
	// Reason is the harness's own reason, for the turn's record.
	Reason string
}

// Gate tracks one harness's availability. Safe for concurrent use.
type Gate struct {
	cfg Config

	mu       sync.Mutex
	down     bool
	since    time.Time
	reason   string
	resetsAt time.Time
	alerted  bool
	engaged  bool
	apiTurns int
	waiting  int
}

// New builds a gate.
func New(cfg Config) *Gate {
	if cfg.AlertAfter <= 0 {
		cfg.AlertAfter = 10 * time.Minute
	}
	if cfg.RetryEvery <= 0 {
		cfg.RetryEvery = 2 * time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	return &Gate{cfg: cfg}
}

// Failed records that the harness declined or failed a turn for a reason
// that is about the harness, not the turn (quota, login, a missing binary,
// a process that will not start). resetsAt is when a quota refusal clears,
// zero when unknown.
func (g *Gate) Failed(reason string, resetsAt time.Time) Verdict {
	var out []Notice
	g.mu.Lock()
	now := g.cfg.Now()
	if !g.down {
		g.down, g.since = true, now
		g.alerted, g.engaged, g.apiTurns = false, false, 0
	}
	g.reason, g.resetsAt = reason, resetsAt
	out = append(out, g.checkLocked(now)...)
	v := Verdict{Reason: reason}
	if g.fallbackAllowedLocked(now) {
		v.UseAPI = true
		if !g.engaged {
			g.engaged = true
			out = append(out, g.noticeLocked(NoticeFallback, now))
		}
	} else {
		v.RetryAt = g.retryAtLocked(now)
	}
	g.mu.Unlock()
	g.send(out)
	return v
}

// Defer is a turn the harness could not take for a reason about the turn
// (busy, timed out): no outage, just try again shortly.
func (g *Gate) Defer(reason string) Verdict {
	return Verdict{Reason: reason, RetryAt: g.cfg.Now().Add(g.cfg.RetryEvery / 2)}
}

// Succeeded records a harness turn that worked. It ends any outage, and
// announces the recovery if the outage had been announced.
func (g *Gate) Succeeded() {
	g.mu.Lock()
	if !g.down {
		g.mu.Unlock()
		return
	}
	now := g.cfg.Now()
	var out []Notice
	if g.alerted || g.engaged {
		out = append(out, g.noticeLocked(NoticeRecovered, now))
	}
	g.down, g.alerted, g.engaged = false, false, false
	g.since, g.reason, g.resetsAt, g.apiTurns = time.Time{}, "", time.Time{}, 0
	g.mu.Unlock()
	g.send(out)
}

// ServedByAPI counts a turn the fallback answered.
func (g *Gate) ServedByAPI() {
	g.mu.Lock()
	g.apiTurns++
	g.mu.Unlock()
}

// SetWaiting tells the gate how many turns are parked, for its notices.
func (g *Gate) SetWaiting(n int) {
	g.mu.Lock()
	g.waiting = n
	g.mu.Unlock()
}

// Tick announces an outage that has lasted AlertAfter even when no new turn
// arrives to notice it. Call it periodically.
func (g *Gate) Tick() {
	g.mu.Lock()
	out := g.checkLocked(g.cfg.Now())
	g.mu.Unlock()
	g.send(out)
}

// FallbackActive reports whether a declared fallback period is in effect:
// the harness is down and the API may be used right now.
func (g *Gate) FallbackActive() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.down && g.fallbackAllowedLocked(g.cfg.Now())
}

// Status is the gate's state, for logs and `karmax doctor`.
type Status struct {
	Down     bool
	Since    time.Time
	Reason   string
	Engaged  bool
	APITurns int
	Waiting  int
}

// Status reports the current state.
func (g *Gate) Status() Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	return Status{Down: g.down, Since: g.since, Reason: g.reason, Engaged: g.engaged && g.fallbackAllowedLocked(g.cfg.Now()),
		APITurns: g.apiTurns, Waiting: g.waiting}
}

// fallbackAllowedLocked: the outage has lasted FallbackAfter, a fallback
// exists, and it is not a quota refusal that clears sooner than that anyway.
func (g *Gate) fallbackAllowedLocked(now time.Time) bool {
	fa := g.cfg.FallbackAfter
	if !g.down || fa <= 0 || !g.cfg.HaveFallback {
		return false
	}
	if now.Sub(g.since) < fa {
		return false
	}
	if !g.resetsAt.IsZero() && g.resetsAt.After(now) && g.resetsAt.Sub(now) < fa {
		return false // the window comes back sooner than the threshold: wait for it
	}
	return true
}

// retryAtLocked is when a parked turn should be tried again: the quota's
// reset when known, else shortly; never later than the moment the fallback
// would engage, so a parked turn is the first to use it.
func (g *Gate) retryAtLocked(now time.Time) time.Time {
	at := now.Add(g.cfg.RetryEvery)
	if !g.resetsAt.IsZero() && g.resetsAt.After(now) {
		at = g.resetsAt.Add(5 * time.Second)
	}
	if fa := g.cfg.FallbackAfter; fa > 0 && g.cfg.HaveFallback {
		if engage := g.since.Add(fa); engage.After(now) && engage.Before(at) {
			at = engage
		}
	}
	if min := now.Add(15 * time.Second); at.Before(min) {
		at = min
	}
	return at
}

func (g *Gate) checkLocked(now time.Time) []Notice {
	if !g.down || g.alerted || now.Sub(g.since) < g.cfg.AlertAfter {
		return nil
	}
	g.alerted = true
	return []Notice{g.noticeLocked(NoticeOutage, now)}
}

func (g *Gate) noticeLocked(kind NoticeKind, now time.Time) Notice {
	n := Notice{Kind: kind, Since: g.since, APITurns: g.apiTurns, Waiting: g.waiting, Reason: g.reason}
	at := g.since.In(g.cfg.Location).Format("15:04")
	switch kind {
	case NoticeOutage:
		n.Title = "Claude Code unavailable"
		n.Text = fmt.Sprintf("Claude Code unavailable since %s (%s); %d turn(s) waiting.", at, orUnknown(g.reason), g.waiting)
		if !g.resetsAt.IsZero() && g.resetsAt.After(now) {
			n.Text += fmt.Sprintf(" The quota window resets at %s.", g.resetsAt.In(g.cfg.Location).Format("15:04"))
		}
		if g.cfg.FallbackAfter > 0 && g.cfg.HaveFallback {
			n.Text += fmt.Sprintf(" API fallback engages after %s of outage.", short(g.cfg.FallbackAfter))
		} else {
			n.Text += " Turns are queued until it is back (no API fallback configured)."
		}
	case NoticeFallback:
		n.Title = "API fallback engaged"
		n.Text = fmt.Sprintf("API fallback engaged: Claude Code has been unavailable since %s (%s), so agent turns now run on the metered API until it recovers.",
			at, orUnknown(g.reason))
	case NoticeRecovered:
		n.Duration = now.Sub(g.since)
		n.Title = "Claude Code recovered"
		n.Text = fmt.Sprintf("Claude Code is back after %s (down since %s). Turns served by the API meanwhile: %d.",
			short(n.Duration), at, g.apiTurns)
	}
	return n
}

func (g *Gate) send(out []Notice) {
	if g.cfg.Notify == nil {
		return
	}
	for _, n := range out {
		g.cfg.Notify(n)
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "no reason given"
	}
	return s
}

func short(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "under a minute"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}
