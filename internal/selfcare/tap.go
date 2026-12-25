// Package selfcare finds KARMAX's own faults, keeps each one as a work item
// until it is really gone, and keeps the last version of what KARMAX changes
// about itself.
//
// Everything here is off until KARMAX_SELFCHECK is 1. A model only says how
// serious a fault is: whether it is there, and whether it has gone, is counted.
package selfcare

import (
	"path"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Enabled is KARMAX_SELFCHECK. Only 1 switches it on.
func Enabled() bool { return switches.On("KARMAX_SELFCHECK") }

// Kinds of outcome.
const (
	KindLog      = "log"      // Path: a source file
	KindRun      = "run"      // Path: a loop's name, "recipe:<name>" for a recipe
	KindTurn     = "turn"     // Path: "turn:<agent>"
	KindDelivery = "delivery" // Path: "delivery:<subscriber>/<event kind>"
	KindCall     = "call"     // Path: the name of a service KARMAX depends on; see Called
)

// Outcome is one thing that failed or worked.
type Outcome struct {
	Kind, Path string
	Message    string // of a failure
	OK         bool
	At         time.Time
	// Began is when the work started, so work that was already running when
	// something was changed does not count for or against the change.
	Began time.Time
}

const (
	maxLines = 5000 // errors kept between two checks
	maxGood  = 20   // good lines kept per file
)

// ownPackage is left out of what the check reads, or it would feed on itself.
// `karmax status` still counts its errors.
const ownPackage = "internal/selfcare/"

// logTap remembers what this process logged since the last check.
type logTap struct {
	module string
	mu     sync.Mutex
	bad    []Outcome
	good   map[string][]Outcome // by kind and path
}

func newLogTap(module string) *logTap {
	return &logTap{module: module, good: map[string][]Outcome{}}
}

func modulePath() string {
	if b, ok := debug.ReadBuildInfo(); ok {
		return b.Main.Path
	}
	return ""
}

var processTap = newLogTap(modulePath())

// Tap returns log with its lines watched, or log itself while switched off.
func Tap(log *zap.Logger) *zap.Logger {
	if !Enabled() {
		return log
	}
	return log.WithOptions(zap.Hooks(func(e zapcore.Entry) error {
		processTap.record(e)
		return nil
	}))
}

// file is the source file's path in the repository, or its last directory and
// name when the line comes from somebody else's module.
func (t *logTap) file(c zapcore.EntryCaller) string {
	if !c.Defined {
		return "unknown"
	}
	name := path.Base(strings.ReplaceAll(c.File, `\`, "/"))
	if rest, ok := strings.CutPrefix(c.Function, t.module+"/"); ok && t.module != "" {
		// "internal/bus.(*Log).run" is in internal/bus.
		dir, last := path.Split(rest)
		pkg, _, _ := strings.Cut(last, ".")
		return dir + pkg + "/" + name
	}
	if i := strings.LastIndex(c.File, "/cmd/"); i >= 0 && strings.HasPrefix(c.Function, "main.") {
		return c.File[i+1:]
	}
	short := c.TrimmedPath()
	if i := strings.LastIndexByte(short, ':'); i >= 0 {
		short = short[:i]
	}
	return short
}

func (t *logTap) record(e zapcore.Entry) {
	// A warning is neither: it may be the same trouble, said more quietly.
	if e.Level == zapcore.WarnLevel {
		return
	}
	o := Outcome{Kind: KindLog, Path: t.file(e.Caller), OK: e.Level < zapcore.WarnLevel, At: e.Time, Began: e.Time}
	if strings.HasPrefix(o.Path, ownPackage) {
		return
	}
	o.Message = e.Message
	t.keep(o)
}

func (t *logTap) keep(o Outcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if o.OK {
		o.Message = ""
		g := append(t.good[o.Kind+o.Path], o)
		if len(g) > maxGood {
			g = g[1:]
		}
		t.good[o.Kind+o.Path] = g
		return
	}
	if len(o.Message) > maxMessage {
		o.Message = o.Message[:maxMessage]
	}
	if len(t.bad) == maxLines {
		t.bad = append(t.bad[:0], t.bad[1:]...)
	}
	t.bad = append(t.bad, o)
}

// Called records one call to a service KARMAX depends on, by the service's
// name. The calls are what tells of a service that is down for everyone while
// each caller quietly manages without it.
func Called(service string, err error) {
	if !Enabled() {
		return
	}
	now := time.Now()
	o := Outcome{Kind: KindCall, Path: service, OK: err == nil, At: now, Began: now}
	if err != nil {
		o.Message = err.Error()
	}
	processTap.keep(o)
}

// read returns what was logged before until, and keeps it: only drop forgets,
// once a check has stored what it made of it.
func (t *logTap) read(until time.Time) []Outcome {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Outcome
	for _, o := range t.bad {
		if o.At.Before(until) {
			out = append(out, o)
		}
	}
	for _, g := range t.good {
		for _, o := range g {
			if o.At.Before(until) {
				out = append(out, o)
			}
		}
	}
	return out
}

func (t *logTap) drop(until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	keep := func(in []Outcome) []Outcome {
		var out []Outcome
		for _, o := range in {
			if !o.At.Before(until) {
				out = append(out, o)
			}
		}
		return out
	}
	t.bad = keep(t.bad)
	for p, g := range t.good {
		if g = keep(g); len(g) == 0 {
			delete(t.good, p)
		} else {
			t.good[p] = g
		}
	}
}
