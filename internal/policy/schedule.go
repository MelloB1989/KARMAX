package policy

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// When the operator may be interrupted, and when what waits is delivered.
//
// Quiet hours hold everything but a critical item until they end; digests are
// the times of day held routine items are delivered, as one message each.
// Both are read in the operator's timezone, and both can be turned off.

// QuietHours is the `policy.quiet` block: {from: "00:30", to: "08:30"}, or
// `off` (or `false`) for none.
type QuietHours struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
	Off  bool   `yaml:"off"`
}

// UnmarshalYAML accepts the block, or a scalar that turns quiet hours off.
func (q *QuietHours) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		switch strings.ToLower(strings.TrimSpace(n.Value)) {
		case "off", "false", "no", "none", "":
			*q = QuietHours{Off: true}
			return nil
		}
		return fmt.Errorf("policy.quiet: %q is not a {from, to} block or off", n.Value)
	}
	type plain QuietHours
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*q = QuietHours(p)
	return nil
}

// DigestTimes is the `policy.digest` list of times of day ("08:30"). Unset
// means the default; an empty list, or `off`, means no digests.
type DigestTimes []string

// UnmarshalYAML accepts a list, or a scalar that turns digests off.
func (d *DigestTimes) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		switch strings.ToLower(strings.TrimSpace(n.Value)) {
		case "off", "false", "no", "none", "":
			*d = DigestTimes{}
			return nil
		}
		*d = DigestTimes{n.Value}
		return nil
	}
	var list []string
	if err := n.Decode(&list); err != nil {
		return err
	}
	if list == nil {
		list = []string{}
	}
	*d = list
	return nil
}

// LearnConfig is the `policy.learn` block: how the operator's reactions to
// pages are read.
type LearnConfig struct {
	// Window is how long after a page the operator's reply counts as a
	// reaction to it; a page with none by then was ignored. Default 2h.
	Window time.Duration `yaml:"window"`
	// IgnoredToDemote is how many ignored pages about the same thing, net of
	// the useful ones, lower its level by one. Default 4.
	IgnoredToDemote int `yaml:"ignored_to_demote"`
	// HalfLife is how fast learned evidence fades. Default 30 days.
	HalfLife time.Duration `yaml:"half_life"`
}

// Defaults for the attention schedule.
var (
	DefaultQuiet  = QuietHours{From: "00:30", To: "08:30"}
	DefaultDigest = DigestTimes{"08:30", "19:00"}
)

const (
	// DefaultHealthGrace is how long a component may be down before the
	// operator is paged about it.
	DefaultHealthGrace = 15 * time.Minute
	// DefaultLearnWindow is how long after a page a reply counts as a
	// reaction to it.
	DefaultLearnWindow = 2 * time.Hour
	// DefaultIgnoredToDemote is the net count of ignored pages that lowers a
	// level.
	DefaultIgnoredToDemote = 4
	// DefaultHalfLife is how fast learned evidence fades.
	DefaultHalfLife = 30 * 24 * time.Hour
	// DefaultCriticalCooldown is how long a critical page about one subject
	// keeps another about it from paging.
	DefaultCriticalCooldown = time.Hour
)

// schedule is the resolved quiet hours, digests and timezone.
type schedule struct {
	loc       *time.Location
	quiet     bool
	quietFrom int // minutes after midnight
	quietTo   int
	digests   []int // minutes after midnight, sorted
	grace     time.Duration
	window    time.Duration
	demoteAt  int
	halfLife  time.Duration
	cooldown  time.Duration
	prefer    []PreferRule
	unread    []string // what could not be read, for the log
}

func parseClock(s string) (int, bool) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func newSchedule(cfg Config) schedule {
	s := schedule{loc: time.Local}
	if tz := strings.TrimSpace(cfg.Timezone); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			s.loc = loc
		} else {
			s.unread = append(s.unread, "timezone "+tz)
		}
	}
	q := DefaultQuiet
	if cfg.Quiet != nil {
		q = *cfg.Quiet
	}
	if !q.Off {
		from, ok1 := parseClock(q.From)
		to, ok2 := parseClock(q.To)
		switch {
		case !ok1 || !ok2:
			s.unread = append(s.unread, "quiet hours "+q.From+"-"+q.To)
			from, _ = parseClock(DefaultQuiet.From)
			to, _ = parseClock(DefaultQuiet.To)
			s.quiet, s.quietFrom, s.quietTo = true, from, to
		case from != to:
			s.quiet, s.quietFrom, s.quietTo = true, from, to
		}
	}
	d := DefaultDigest
	if cfg.Digest != nil {
		d = cfg.Digest
	}
	seen := map[int]bool{}
	for _, at := range d {
		m, ok := parseClock(at)
		if !ok {
			s.unread = append(s.unread, "digest time "+at)
			continue
		}
		if !seen[m] {
			seen[m] = true
			s.digests = append(s.digests, m)
		}
	}
	sort.Ints(s.digests)
	s.grace = cfg.HealthGrace
	if s.grace <= 0 {
		s.grace = DefaultHealthGrace
	}
	s.window = cfg.Learn.Window
	if s.window <= 0 {
		s.window = DefaultLearnWindow
	}
	s.demoteAt = cfg.Learn.IgnoredToDemote
	if s.demoteAt <= 0 {
		s.demoteAt = DefaultIgnoredToDemote
	}
	s.halfLife = cfg.Learn.HalfLife
	if s.halfLife <= 0 {
		s.halfLife = DefaultHalfLife
	}
	s.cooldown = cfg.CriticalCooldown
	if s.cooldown <= 0 {
		s.cooldown = DefaultCriticalCooldown
	}
	for _, r := range cfg.Prefer {
		lvl := strings.ToLower(strings.TrimSpace(r.Level))
		named := strings.TrimSpace(r.Source+r.Type+r.Subject+r.Contains) != ""
		short := r.Contains != "" && len([]rune(strings.TrimSpace(r.Contains))) < 3
		if (lvl != "urgent" && lvl != "routine" && lvl != "log") || !named || short {
			s.unread = append(s.unread, fmt.Sprintf("prefer %+v (needs a level of urgent, routine or log, and something to match)", r))
			continue
		}
		r.Level = lvl
		s.prefer = append(s.prefer, r)
	}
	return s
}

// at is the instant of minute-of-day m on now's local date.
func (s schedule) at(now time.Time, m int) time.Time {
	l := now.In(s.loc)
	return time.Date(l.Year(), l.Month(), l.Day(), m/60, m%60, 0, 0, s.loc)
}

func (s schedule) minuteOf(now time.Time) int {
	l := now.In(s.loc)
	return l.Hour()*60 + l.Minute()
}

// next is the first instant of minute-of-day m strictly after now.
func (s schedule) next(now time.Time, m int) time.Time {
	t := s.at(now, m)
	if !t.After(now) {
		l := now.In(s.loc).AddDate(0, 0, 1)
		t = time.Date(l.Year(), l.Month(), l.Day(), m/60, m%60, 0, 0, s.loc)
	}
	return t
}

// Location is the operator's timezone.
func (p Policy) Location() *time.Location { return p.sched.loc }

// Unread lists the schedule settings that could not be read and fell back to
// their defaults.
func (p Policy) Unread() []string { return append([]string(nil), p.sched.unread...) }

// HasQuietHours reports whether quiet hours are on.
func (p Policy) HasQuietHours() bool { return p.sched.quiet }

// InQuiet reports whether now falls in the operator's quiet hours.
func (p Policy) InQuiet(now time.Time) bool {
	s := p.sched
	if !s.quiet {
		return false
	}
	m := s.minuteOf(now)
	if s.quietFrom < s.quietTo {
		return m >= s.quietFrom && m < s.quietTo
	}
	return m >= s.quietFrom || m < s.quietTo
}

// QuietEnd is when the quiet hours now falls in end; zero outside them.
func (p Policy) QuietEnd(now time.Time) time.Time {
	if !p.InQuiet(now) {
		return time.Time{}
	}
	return p.sched.next(now, p.sched.quietTo)
}

// NextDigest is the next digest after now, moved to the end of quiet hours
// when it falls inside them; zero when digests are off.
func (p Policy) NextDigest(now time.Time) time.Time {
	var best time.Time
	for _, m := range p.sched.digests {
		t := p.sched.next(now, m)
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	if best.IsZero() {
		return best
	}
	if end := p.QuietEnd(best); !end.IsZero() {
		return end
	}
	return best
}

// HasDigests reports whether any digest times are set.
func (p Policy) HasDigests() bool { return len(p.sched.digests) > 0 }

// HealthGrace is how long a component may be down before it pages.
func (p Policy) HealthGrace() time.Duration { return p.sched.grace }

// LearnWindow is how long after a page a reply counts as a reaction to it.
func (p Policy) LearnWindow() time.Duration { return p.sched.window }

// IgnoredToDemote is the net count of ignored pages that lowers a level.
func (p Policy) IgnoredToDemote() int { return p.sched.demoteAt }

// HalfLife is how fast learned evidence fades.
func (p Policy) HalfLife() time.Duration { return p.sched.halfLife }

// CriticalCooldown is how long a critical page about one subject keeps
// another about it from paging.
func (p Policy) CriticalCooldown() time.Duration { return p.sched.cooldown }

// Preferences are the attention preferences written in karmax.yaml.
func (p Policy) Preferences() []PreferRule { return append([]PreferRule(nil), p.sched.prefer...) }
