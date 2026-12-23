// Package motion is the TUI's animation math: values that ease or spring to
// their target, one-shot runs and color fades. Everything is a function of
// the time given to At, never of how many frames were drawn, so a late or
// skipped frame lands where it should.
package motion

import (
	"math"
	"time"
)

const (
	// FrameEvery is the wait between frames while something moves: about 30 fps.
	FrameEvery = 33 * time.Millisecond
	// AmbientEvery is the wait while only an endless pulse or shimmer shows.
	AmbientEvery = 100 * time.Millisecond

	stiffness = 14.0        // the spring's rate, 1/s: it settles in about 0.5 s
	settled   = 0.01        // a spring this close to its target, as a share of its way, is there
	springMax = time.Second // no spring runs longer
)

// EaseOut is the ease-out cubic of p, held to 0–1.
func EaseOut(p float64) float64 {
	p = clamp(p)
	return 1 - math.Pow(1-p, 3)
}

func clamp(p float64) float64 { return math.Max(0, math.Min(p, 1)) }

// track is a value on its way from from to to.
type track struct {
	from, to float64
	vel      float64 // a spring's speed when it set off, 1/s
	at       time.Time
	dur      time.Duration // an eased value's; 0: a spring
}

// value is the track at now, its speed, and whether it still moves.
func (k *track) value(now time.Time) (x, v float64, moving bool) {
	el := max(0, now.Sub(k.at))
	d := k.from - k.to
	if d == 0 {
		return k.to, 0, false
	}
	if k.dur > 0 {
		if el >= k.dur {
			return k.to, 0, false
		}
		return k.to + d*(1-EaseOut(float64(el)/float64(k.dur))), 0, true
	}
	// Critically damped: x = to + (d + b·t)·e^(−ωt). Leftover speed could carry it past: it stops at the target.
	t := el.Seconds()
	b := k.vel + stiffness*d
	y, e := d+b*t, math.Exp(-stiffness*t)
	if el >= springMax || y*d <= 0 || math.Abs(y*e) < settled*math.Abs(d) {
		return k.to, 0, false
	}
	return k.to + y*e, (b - stiffness*y) * e, true
}

type run struct {
	at  time.Time
	dur time.Duration
}

// Set is the values and runs in motion, by key. A nil or switched-off Set
// is always at rest: every value is its target and no run ever starts.
type Set struct {
	on      bool
	now     time.Time
	tracks  map[string]*track
	runs    map[string]run
	ambient bool
}

// New is an empty Set; on false keeps everything still.
func New(on bool) *Set {
	return &Set{on: on, tracks: map[string]*track{}, runs: map[string]run{}}
}

// On says whether anything may move.
func (s *Set) On() bool { return s != nil && s.on }

// At sets the time every value is read at.
func (s *Set) At(now time.Time) {
	if s != nil {
		s.now = now
	}
}

// Draw begins a drawing: what it does not ask for again no longer pulses.
func (s *Set) Draw() {
	if s != nil {
		s.ambient = false
	}
}

// Spring is key's value on a critically damped spring to target. The first
// target is taken as it is; a new one starts from where the value is.
func (s *Set) Spring(key string, target float64) float64 { return s.follow(key, target, 0) }

// Ease is key's value on an ease-out to target that takes dur.
func (s *Set) Ease(key string, target float64, dur time.Duration) float64 {
	return s.follow(key, target, max(dur, 1))
}

func (s *Set) follow(key string, target float64, dur time.Duration) float64 {
	if !s.On() {
		return target
	}
	k := s.tracks[key]
	if k == nil {
		s.tracks[key] = &track{from: target, to: target, at: s.now, dur: dur}
		return target
	}
	x, v, _ := k.value(s.now)
	if k.to != target {
		*k = track{from: x, to: target, vel: v, at: s.now, dur: dur}
	}
	return x
}

// Start begins a one-shot run of dur, again if key runs already.
func (s *Set) Start(key string, dur time.Duration) {
	if s.On() && dur > 0 {
		s.runs[key] = run{at: s.now, dur: dur}
	}
}

// Stop ends key's run.
func (s *Set) Stop(key string) {
	if s != nil {
		delete(s.runs, key)
	}
}

// Run is how far key's run is, 0–1 and linear in time; not ok when it is over
// or never began.
func (s *Set) Run(key string) (p float64, ok bool) {
	if !s.On() {
		return 1, false
	}
	r, ok := s.runs[key]
	if !ok {
		return 1, false
	}
	el := max(0, s.now.Sub(r.at))
	if el >= r.dur {
		delete(s.runs, key)
		return 1, false
	}
	return float64(el) / float64(r.dur), true
}

// Phase is where an endless cycle of period is, 0–1, and keeps frames coming
// while the drawing asks for it.
func (s *Set) Phase(period time.Duration) float64 {
	if !s.On() || period <= 0 {
		return 0
	}
	s.ambient = true
	return float64(s.now.UnixNano()%int64(period)) / float64(period)
}

// Moving says whether a value or a run is on its way.
func (s *Set) Moving() bool {
	if !s.On() {
		return false
	}
	for key := range s.runs {
		if _, ok := s.Run(key); ok {
			return true
		}
	}
	for _, k := range s.tracks {
		if _, _, m := k.value(s.now); m {
			return true
		}
	}
	return false
}

// Wait is how long until the next frame is due, 0 when none is.
func (s *Set) Wait() time.Duration {
	switch {
	case s.Moving():
		return FrameEvery
	case s.On() && s.ambient:
		return AmbientEvery
	}
	return 0
}

// Reset forgets every value and run: what is drawn next is new.
func (s *Set) Reset() {
	if s != nil {
		clear(s.tracks)
		clear(s.runs)
		s.ambient = false
	}
}
