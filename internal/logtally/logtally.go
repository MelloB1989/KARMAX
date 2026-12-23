// Package logtally counts the error lines this process logs, by source file,
// so `karmax status` can show them without knowing where the log goes.
package logtally

import (
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// keepHours is how far back counts reach. Older hours are dropped.
const keepHours = 48

// maxMessage bounds the last message kept per file, in characters.
const maxMessage = 200

// FileCount is the error lines one source file logged.
type FileCount struct {
	File   string    `json:"file"`
	Count  int       `json:"count"`
	Last   string    `json:"last"`
	LastAt time.Time `json:"last_at"`
}

type counter struct {
	mu      sync.Mutex
	started time.Time
	buckets map[int64]map[string]FileCount // by unix hour, then file
}

func newCounter(started time.Time) *counter {
	return &counter{started: started, buckets: map[int64]map[string]FileCount{}}
}

var process = newCounter(time.Now())

// Attach returns log with every error line it writes counted.
func Attach(log *zap.Logger) *zap.Logger {
	return log.WithOptions(zap.Hooks(func(e zapcore.Entry) error {
		process.record(e)
		return nil
	}))
}

// Since returns the counts from about from onwards, most first, and the moment
// they really start: counts are in memory, so never before the process did.
// Whole hours are counted, so up to an hour before from may be included.
func Since(from time.Time) ([]FileCount, time.Time) { return process.since(from) }

func (c *counter) record(e zapcore.Entry) {
	if e.Level < zapcore.ErrorLevel {
		return
	}
	file := "unknown"
	if e.Caller.Defined {
		file = e.Caller.TrimmedPath()
		if i := strings.LastIndexByte(file, ':'); i >= 0 {
			file = file[:i]
		}
	}
	msg := e.Message
	if r := []rune(msg); len(r) > maxMessage {
		msg = string(r[:maxMessage]) + "…"
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	hour := e.Time.Unix() / 3600
	if c.buckets[hour] == nil {
		c.buckets[hour] = map[string]FileCount{}
		for old := range c.buckets {
			if old < hour-keepHours {
				delete(c.buckets, old)
			}
		}
	}
	f := c.buckets[hour][file]
	c.buckets[hour][file] = FileCount{File: file, Count: f.Count + 1, Last: msg, LastAt: e.Time}
}

func (c *counter) since(from time.Time) ([]FileCount, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	byFile := map[string]FileCount{}
	for hour, files := range c.buckets {
		if hour < from.Unix()/3600 {
			continue
		}
		for name, f := range files {
			sum := byFile[name]
			if sum.Count == 0 || f.LastAt.After(sum.LastAt) {
				sum.File, sum.Last, sum.LastAt = f.File, f.Last, f.LastAt
			}
			sum.Count += f.Count
			byFile[name] = sum
		}
	}
	out := make([]FileCount, 0, len(byFile))
	for _, f := range byFile {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].File < out[j].File
	})
	if from.Before(c.started) {
		from = c.started
	}
	return out, from
}
