package chatmemory

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// What capture may do in one day.
//
// A model that misreads its instructions, or a loop in a session, could fill
// memory with thousands of facts before anyone looks. So the day has a hard
// end, kept in the database: a restart does not start it again. It is an
// alarm and not a target, as a normal day comes to a third of it.

// KV is where capture keeps its state between passes and restarts.
// store.Store is one.
type KV interface {
	KVGet(group, key string) (string, bool, error)
	KVSet(group, key, value string, ttl time.Duration) error
	KVDelete(group, key string) error
	KVList(group string) ([]store.KVEntry, error)
}

// DayLimit is what one day (UTC) may come to. Zero fields take the defaults.
type DayLimit struct {
	Facts int // facts and notes written (30)
	Chars int // characters written (8,000)
	Read  int // characters shown to the model (2,000,000)
}

func (l DayLimit) withDefaults() DayLimit {
	if l.Facts <= 0 {
		l.Facts = 30
	}
	if l.Chars <= 0 {
		l.Chars = 8_000
	}
	if l.Read <= 0 {
		l.Read = 2_000_000
	}
	return l
}

// maxFact is the longest text kept as one fact. More is not a restatement.
const maxFact = 1000

// CaptureDay is one day's account.
type CaptureDay struct {
	Day    string        `json:"day"`
	Facts  int           `json:"facts"`
	Chars  int           `json:"chars"`
	Read   int           `json:"read"`
	Counts CaptureCounts `json:"counts"`
	Limit  DayLimit      `json:"limit"`
	// Full: something had to wait for the next day.
	Full bool `json:"full,omitempty"`
	Told bool `json:"told,omitempty"`
}

const (
	captureGroup = "memory-capture"
	leftGroup    = "memory-capture-left"
	passKey      = "pass"
	autoKey      = "files"
	dayKept      = 60 * 24 * time.Hour
)

// errDayFull ends a pass: the rest waits for the next day.
var errDayFull = errors.New("chatmemory: the day's limit of capture is reached")

func dayOf(t time.Time) string { return t.UTC().Format("2006-01-02") }

func readDay(kv KV, day string) (CaptureDay, error) {
	d := CaptureDay{Day: day}
	raw, ok, err := kv.KVGet(captureGroup, "day:"+day)
	if err != nil || !ok {
		return d, err
	}
	// Unreadable is an error and not a new day: a bound that forgets is none.
	err = json.Unmarshal([]byte(raw), &d)
	return d, err
}

// today is the account of the current day, changed by change and stored.
func (c *Capturer) today(change func(*CaptureDay) error) (CaptureDay, error) {
	d, err := readDay(c.kv, dayOf(c.cfg.Now()))
	if err != nil {
		return d, err
	}
	d.Limit = c.cfg.Limit
	cerr := change(&d)
	raw, err := json.Marshal(d)
	if err != nil {
		return d, err
	}
	if err := c.kv.KVSet(captureGroup, "day:"+d.Day, string(raw), dayKept); err != nil {
		return d, errors.Join(cerr, err)
	}
	return d, cerr
}

// mayRead counts n characters as shown to the model, or ends the day.
func (c *Capturer) mayRead(n int) error {
	if c.mem == nil {
		return nil // a dry run
	}
	_, err := c.today(func(d *CaptureDay) error {
		if d.Facts >= d.Limit.Facts || d.Chars >= d.Limit.Chars || d.Read+n > d.Limit.Read && d.Read > 0 {
			d.Full = true
			return errDayFull
		}
		d.Read += n
		return nil
	})
	return err
}

// mayWrite counts a fact before it is written, so that a crash can only leave
// the day smaller than its limit.
func (c *Capturer) mayWrite(fact string) error {
	n := len([]rune(fact))
	_, err := c.today(func(d *CaptureDay) error {
		if d.Facts >= d.Limit.Facts || d.Chars+n > d.Limit.Chars {
			d.Full = true
			return errDayFull
		}
		d.Facts, d.Chars = d.Facts+1, d.Chars+n
		return nil
	})
	return err
}

// wrote adds what became of facts to the day; a fact that was not written
// after all is given back.
func (c *Capturer) wrote(fs ...Captured) error {
	if c.mem == nil || len(fs) == 0 {
		return nil
	}
	_, err := c.today(func(d *CaptureDay) error {
		var r CaptureResult
		r.add(fs)
		d.Counts = d.Counts.plus(r.Counts)
		for _, f := range fs {
			if f.back && d.Facts > 0 {
				d.Facts, d.Chars = d.Facts-1, max(0, d.Chars-len([]rune(f.Fact)))
			}
		}
		return nil
	})
	return err
}

func (a CaptureCounts) plus(b CaptureCounts) CaptureCounts {
	return CaptureCounts{Keep: a.Keep + b.Keep, Until: a.Until + b.Until, Drop: a.Drop + b.Drop, Same: a.Same + b.Same, Refused: a.Refused + b.Refused}
}

// alarm tells once a day that the limit was reached.
func (c *Capturer) alarm() {
	if c.mem == nil {
		return
	}
	d, err := readDay(c.kv, dayOf(c.cfg.Now()))
	if err != nil || d.Told || !d.Full && d.Facts < d.Limit.Facts {
		return
	}
	c.log.Error("capture: the day's limit is reached; the rest waits. A normal day comes to a third of it: look at what it keeps")
	if c.cfg.Alarm != nil {
		if err := c.cfg.Alarm(d); err != nil {
			return // told again next pass
		}
	}
	_, _ = c.today(func(d *CaptureDay) error { d.Told = true; return nil })
}

// pass is what is stored of the last pass, or of the last sync of files.
type pass struct {
	At     time.Time `json:"at"`
	Err    string    `json:"err,omitempty"`
	Paused string    `json:"paused,omitempty"` // it waits for a person
}

func setPass(kv KV, key string, p pass) error {
	raw, _ := json.Marshal(p)
	return kv.KVSet(captureGroup, key, string(raw), 0)
}

func getPass(kv KV, key string) (p pass, err error) {
	raw, ok, err := kv.KVGet(captureGroup, key)
	if err == nil && ok {
		err = json.Unmarshal([]byte(raw), &p)
	}
	return p, err
}

// NotePass stores when a pass of capture ended and how.
func NotePass(kv KV, at time.Time, err error) error {
	return setPass(kv, passKey, pass{At: at, Err: errText(err)})
}

// NoteFiles stores how a sync of Claude's memory files ended.
func NoteFiles(kv KV, at time.Time, err error) error {
	p := pass{At: at}
	var many *TooManyError
	if errors.As(err, &many) {
		p.Paused = many.Error()
	} else {
		p.Err = errText(err)
	}
	return setPass(kv, autoKey, p)
}

// LastPass is when capture last ran, zero when it never did.
func LastPass(kv KV) time.Time {
	p, _ := getPass(kv, passKey)
	return p.At
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return oneLine(err.Error(), 200)
}

// CaptureLine is the condition of capture as one line, "" when it never ran.
func CaptureLine(kv KV, now time.Time) string {
	var parts []string
	p, err := getPass(kv, passKey)
	if err != nil {
		return "could not be read: " + err.Error()
	}
	if !p.At.IsZero() {
		d, err := readDay(kv, dayOf(now))
		if err != nil {
			return "could not be read: " + err.Error()
		}
		if d.Limit == (DayLimit{}) {
			d.Limit = d.Limit.withDefaults()
		}
		line := fmt.Sprintf("today (UTC) %d of at most %d facts, %d of %d characters; kept %d, until a date %d, dropped %d, already known %d, refused %d; last pass %s ago",
			d.Facts, d.Limit.Facts, d.Chars, d.Limit.Chars, d.Counts.Keep, d.Counts.Until, d.Counts.Drop, d.Counts.Same, d.Counts.Refused,
			now.Sub(p.At).Round(time.Minute))
		if d.Full || d.Facts >= d.Limit.Facts {
			line = "ALARM, the day's limit is reached and the rest waits: " + line
		}
		if left, err := kv.KVList(leftGroup); err == nil && len(left) > 0 {
			line += fmt.Sprintf("; facts of %d sessions wait to be written", len(left))
		}
		if p.Err != "" {
			line += "; it failed: " + p.Err
		}
		parts = append(parts, line)
	}
	if a, err := getPass(kv, autoKey); err == nil && !a.At.IsZero() {
		switch {
		case a.Paused != "":
			parts = append(parts, "Claude's memory files: "+a.Paused)
		case a.Err != "":
			parts = append(parts, "Claude's memory files failed: "+a.Err)
		default:
			parts = append(parts, fmt.Sprintf("Claude's memory files: in step %s ago", now.Sub(a.At).Round(time.Minute)))
		}
	}
	return strings.Join(parts, ". ")
}

// memKV is a KV that is gone with the process.
type memKV struct {
	mu   sync.Mutex
	rows map[string]map[string]string
}

func (m *memKV) KVGet(group, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.rows[group][key]
	return v, ok, nil
}

func (m *memKV) KVSet(group, key, value string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]map[string]string{}
	}
	if m.rows[group] == nil {
		m.rows[group] = map[string]string{}
	}
	m.rows[group][key] = value
	return nil
}

func (m *memKV) KVDelete(group, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows[group], key)
	return nil
}

func (m *memKV) KVList(group string) ([]store.KVEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.KVEntry
	for k, v := range m.rows[group] {
		out = append(out, store.KVEntry{Group: group, Key: k, Value: v})
	}
	return out, nil
}
