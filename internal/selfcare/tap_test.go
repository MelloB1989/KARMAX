package selfcare

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func line(at time.Time, level zapcore.Level, fn, file, msg string) zapcore.Entry {
	return zapcore.Entry{Time: at, Level: level, Message: msg,
		Caller: zapcore.EntryCaller{Defined: true, Function: fn, File: file, Line: 7}}
}

func TestTheTapNamesAFileByItsPathInTheRepository(t *testing.T) {
	now := time.Now()
	tap := newLogTap("example.org/app")
	tap.record(line(now, zapcore.ErrorLevel, "example.org/app/internal/bus.(*Log).run", "/build/x/internal/bus/bus.go", "a"))
	tap.record(line(now, zapcore.ErrorLevel, "other.org/lib/pool.New", "/mod/other.org/lib@v1/pool/pool.go", "b"))
	tap.record(line(now, zapcore.ErrorLevel, "main.newStartCmd.func1", "/build/x/cmd/app/run.go", "d"))
	tap.record(zapcore.Entry{Time: now, Level: zapcore.ErrorLevel, Message: "c"})
	var paths []string
	for _, o := range tap.read(now.Add(time.Second)) {
		paths = append(paths, o.Path)
	}
	want := []string{"internal/bus/bus.go", "pool/pool.go", "cmd/app/run.go", "unknown"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Errorf("paths = %q, want %q", paths, want)
	}
}

func TestTheTapKeepsErrorsAndGoodLinesAndNothingElse(t *testing.T) {
	now := time.Now()
	tap := newLogTap("m")
	rec := func(l zapcore.Level, file string) { tap.record(line(now, l, "m/p.f", "/b/p/"+file, "x")) }
	rec(zapcore.ErrorLevel, "a.go")
	rec(zapcore.WarnLevel, "a.go") // neither: it may be the same trouble said quietly
	rec(zapcore.InfoLevel, "a.go")
	var bad, good int
	for _, o := range tap.read(now.Add(time.Second)) {
		if o.OK {
			good++
		} else {
			bad++
		}
	}
	if bad != 1 || good != 1 {
		t.Errorf("%d errors and %d good lines", bad, good)
	}
}

// The check must not find faults in its own trouble: it would feed itself.
func TestTheTapLeavesItsOwnPackageOut(t *testing.T) {
	now := time.Now()
	tap := newLogTap("m")
	tap.record(line(now, zapcore.ErrorLevel, "m/internal/selfcare.(*Checker).Step", "/b/internal/selfcare/check.go", "x"))
	if got := tap.read(now.Add(time.Second)); len(got) != 0 {
		t.Errorf("recorded %+v", got)
	}
}

func TestLinesStayUntilTheyAreDropped(t *testing.T) {
	now := time.Now()
	tap := newLogTap("m")
	tap.record(line(now, zapcore.ErrorLevel, "m/p.f", "/b/p/a.go", "old"))
	tap.record(line(now.Add(time.Minute), zapcore.ErrorLevel, "m/p.f", "/b/p/a.go", "new"))
	until := now.Add(time.Second)
	if a, b := len(tap.read(until)), len(tap.read(until)); a != 1 || b != 1 {
		t.Fatalf("read %d then %d", a, b)
	}
	tap.drop(until)
	if got := tap.read(now.Add(time.Hour)); len(got) != 1 || got[0].Message != "new" {
		t.Errorf("left %+v", got)
	}
}

func TestAStormOfLinesIsBounded(t *testing.T) {
	now := time.Now()
	tap := newLogTap("m")
	for i := 0; i < 3*maxLines; i++ {
		tap.record(line(now, zapcore.ErrorLevel, "m/p.f", "/b/p/a.go", "x"))
		tap.record(line(now, zapcore.InfoLevel, "m/p.f", "/b/p/a.go", "x"))
	}
	if n := len(tap.read(now.Add(time.Second))); n > maxLines+maxGood {
		t.Errorf("%d lines kept", n)
	}
}

func TestTheTapIsOffUnlessSwitchedOn(t *testing.T) {
	core, _ := observer.New(zapcore.InfoLevel)
	log := zap.New(core)
	for _, v := range []string{"", "0", "no", "maybe", " "} { // switches-same: on and true are on
		t.Setenv("KARMAX_SELFCHECK", v)
		if Tap(log) != log {
			t.Errorf("KARMAX_SELFCHECK=%q changed the logger", v)
		}
	}
	t.Setenv("KARMAX_SELFCHECK", "1")
	if Tap(log) == log {
		t.Error("switched on, the logger is not watched")
	}
}

func TestCallsAreKeptOnlyWhenSwitchedOn(t *testing.T) {
	was := processTap
	t.Cleanup(func() { processTap = was })
	processTap = newLogTap("m")
	t.Setenv("KARMAX_SELFCHECK", "")
	Called("a service", errors.New("402"))
	if got := processTap.read(time.Now().Add(time.Hour)); len(got) != 0 {
		t.Errorf("off, it kept %+v", got)
	}
	t.Setenv("KARMAX_SELFCHECK", "1")
	Called("a service", errors.New("402"))
	Called("a service", nil)
	got := processTap.read(time.Now().Add(time.Hour))
	if len(got) != 2 || got[0].Kind != KindCall || got[0].Message != "402" || got[0].OK || !got[1].OK {
		t.Errorf("kept %+v", got)
	}
}
