package logtally

import (
	"testing"
	"time"

	"go.uber.org/zap/zapcore"
)

func entry(at time.Time, level zapcore.Level, file, msg string) zapcore.Entry {
	return zapcore.Entry{Time: at, Level: level, Message: msg,
		Caller: zapcore.EntryCaller{Defined: true, File: "/src/internal/" + file, Line: 7}}
}

func TestErrorsAreGroupedByFileWithinTheWindow(t *testing.T) {
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	c := newCounter(now.Add(-48 * time.Hour))
	c.record(entry(now.Add(-30*time.Hour), zapcore.ErrorLevel, "bus/bus.go", "old"))
	c.record(entry(now.Add(-2*time.Hour), zapcore.ErrorLevel, "bus/bus.go", "first"))
	c.record(entry(now.Add(-time.Hour), zapcore.ErrorLevel, "bus/bus.go", "second"))
	c.record(entry(now.Add(-time.Hour), zapcore.ErrorLevel, "agent/agent.go", "other"))
	c.record(entry(now, zapcore.WarnLevel, "agent/agent.go", "only a warning"))

	files, since := c.since(now.Add(-24 * time.Hour))
	if len(files) != 2 || files[0].File != "bus/bus.go" || files[0].Count != 2 || files[0].Last != "second" || files[1].Count != 1 {
		t.Fatalf("files = %+v", files)
	}
	if !since.Equal(now.Add(-24 * time.Hour)) {
		t.Errorf("since = %v", since)
	}
}

// Counts live in memory, so a fresh process must say how little it has seen.
func TestTheWindowStartsNoEarlierThanTheCounter(t *testing.T) {
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Minute)
	if _, since := newCounter(started).since(now.Add(-24 * time.Hour)); !since.Equal(started) {
		t.Errorf("since = %v, want %v", since, started)
	}
}

func TestOldBucketsAreDropped(t *testing.T) {
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	c := newCounter(now)
	for h := 0; h < 500; h++ {
		c.record(entry(now.Add(time.Duration(h)*time.Hour), zapcore.ErrorLevel, "a/a.go", "x"))
	}
	if n := len(c.buckets); n > keepHours+1 {
		t.Errorf("%d hourly buckets kept", n)
	}
}
