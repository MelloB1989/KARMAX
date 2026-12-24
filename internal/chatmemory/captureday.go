package chatmemory

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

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
	Calls int // times the model is asked (200)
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
	if l.Calls <= 0 {
		l.Calls = 200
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
	Calls  int           `json:"calls"`
	Counts CaptureCounts `json:"counts"`
	Limit  DayLimit      `json:"limit"`
	// Full: something had to wait for the next day.
	Full bool `json:"full,omitempty"`
	// Waits is how many sessions the last pass left for a later one. Behind:
	// they were more than the rest of the day reads.
	Waits  int  `json:"waits,omitempty"`
	Behind bool `json:"behind,omitempty"`
	Told   bool `json:"told,omitempty"`
}

const (
	captureGroup = "memory-capture"
	leftGroup    = "memory-capture-left"
	passKey      = "pass"
	autoKey      = "files"
	dayKept      = 60 * 24 * time.Hour
)

// These end a pass: the rest waits for the next day, or for the next pass.
var (
	errDayFull  = errors.New("chatmemory: the day's limit of capture is reached")
	errPassFull = errors.New("chatmemory: the pass has asked the model as often as it may")
)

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

// mayRead counts n characters as shown to the model, which is asked calls
// times for them, or ends the pass or the day. It leaves room for one call
// more, to judge what they give: see judging.
func (c *Capturer) mayRead(n, calls int) error {
	if c.mem == nil {
		return nil // a dry run
	}
	need := 0
	if calls > 0 {
		need = calls + 1
	}
	if c.asked > 0 && c.asked+need > c.cfg.MaxCalls {
		return errPassFull
	}
	_, err := c.today(func(d *CaptureDay) error {
		if d.Facts >= d.Limit.Facts || d.Chars >= d.Limit.Chars || d.Read+n > d.Limit.Read && d.Read > 0 ||
			d.Calls >= d.Limit.Calls || d.Calls+need > d.Limit.Calls {
			d.Full = true
			return errDayFull
		}
		d.Read, d.Calls = d.Read+n, d.Calls+calls
		return nil
	})
	if err == nil {
		c.asked += calls
	}
	return err
}

// judging counts the call mayRead left room for.
func (c *Capturer) judging() error {
	if c.mem == nil {
		return nil
	}
	c.asked++
	_, err := c.today(func(d *CaptureDay) error { d.Calls++; return nil })
	return err
}

// leaves notes how many sessions wait for a later pass.
func (c *Capturer) leaves(n int) error {
	if c.mem == nil {
		return nil
	}
	_, err := c.today(func(d *CaptureDay) error {
		d.Waits = n
		// A session takes two calls: one to read it and one to judge.
		d.Behind = d.Behind || n > 0 && 2*n > d.Limit.Calls-d.Calls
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

// alarm tells once a day that the limit was reached, or will be before all is
// read.
func (c *Capturer) alarm() {
	if c.mem == nil {
		return
	}
	d, err := readDay(c.kv, dayOf(c.cfg.Now()))
	if err != nil || d.Told || !d.Full && !d.Behind && d.Facts < d.Limit.Facts {
		return
	}
	c.log.Error("capture: more than a day may come to; the rest waits, the newest sessions first, and what is older than the lookback is not read",
		zap.Any("day", d))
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

// forkGroup has a row for each transcript whose own turns were too old to read.
const forkGroup = "memory-capture-forks"

// lostTurns are the turns of a transcript that were not read, up to an offset.
type lostTurns struct {
	Turns int   `json:"turns"`
	Upto  int64 `json:"upto"`
}

// tellForks stores how many turns of a session's transcripts were too old when
// they could first be read, and logs it once for each transcript.
func (c *Capturer) tellForks(session string) {
	for path, r := range c.src.read[session] {
		if len(r.lost) == 0 || c.src.kept == nil {
			continue
		}
		var l lostTurns
		raw, known, err := c.kv.KVGet(forkGroup, placeKey(path))
		if err == nil && known {
			err = json.Unmarshal([]byte(raw), &l)
		}
		if err == nil {
			had := l
			for _, off := range r.lost {
				if !known || off > had.Upto { // else counted before a restart
					l.Turns, l.Upto = l.Turns+1, max(l.Upto, off)
				}
			}
			if l != had {
				b, _ := json.Marshal(l)
				err = c.kv.KVSet(forkGroup, placeKey(path), string(b), placeKept)
			}
		}
		if err != nil {
			c.log.Warn("capture: turns that were not read are not counted; tried again next pass", zap.String("session", session), zap.Error(err))
			continue
		}
		r.lost = nil
		if !known {
			c.log.Warn("capture: a forked session's own turns are older than capture looks back and are not read",
				zap.String("transcript", r.tr.ID), zap.Int("turns", l.Turns), zap.Duration("lookback", c.cfg.Lookback))
		}
	}
}

// forksLine is what the status says of them, "" when there are none.
func forksLine(kv KV) string {
	rows, err := kv.KVList(forkGroup)
	if err != nil || len(rows) == 0 {
		return ""
	}
	n := 0
	for _, r := range rows {
		var l lostTurns
		if json.Unmarshal([]byte(r.Value), &l) == nil {
			n += l.Turns
		}
	}
	return fmt.Sprintf("; %d turns of %d forked sessions were too old and are not read", n, len(rows))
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
		line := fmt.Sprintf("today (UTC) %d of at most %d facts, %d of %d characters, the model asked %d of %d times; kept %d, until a date %d, dropped %d, already known %d, refused %d; last pass %s ago",
			d.Facts, d.Limit.Facts, d.Chars, d.Limit.Chars, d.Calls, d.Limit.Calls, d.Counts.Keep, d.Counts.Until, d.Counts.Drop, d.Counts.Same, d.Counts.Refused,
			now.Sub(p.At).Round(time.Minute))
		if d.Full || d.Facts >= d.Limit.Facts {
			line = "ALARM, the day's limit is reached and the rest waits: " + line
		}
		if d.Waits > 0 {
			line += fmt.Sprintf("; %d sessions wait to be read, the newest first", d.Waits)
		}
		if left, err := kv.KVList(leftGroup); err == nil && len(left) > 0 {
			line += fmt.Sprintf("; facts of %d sessions wait to be written", len(left))
		}
		line += forksLine(kv)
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
