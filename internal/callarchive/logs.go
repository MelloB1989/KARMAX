package callarchive

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// entry is one log record: a timestamped line and the untimed lines after it.
type entry struct {
	at   time.Time
	tod  time.Duration
	full bool
	day  int
	file int
	text string
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// parseStamp reads a line's leading time: zap's ISO time, Go's log time, a zap JSON line, or a time of day alone.
func parseStamp(line string) (at time.Time, tod time.Duration, full, ok bool) {
	if strings.HasPrefix(line, "{") {
		var j struct {
			TS any `json:"ts"`
		}
		if json.Unmarshal([]byte(line), &j) == nil {
			switch v := j.TS.(type) {
			case float64:
				return time.Unix(0, int64(v*1e9)), 0, true, true
			case string:
				if t, err := parseTime(v); err == nil {
					return t, 0, true, true
				}
			}
		}
		return time.Time{}, 0, false, false
	}
	if len(line) >= 19 && isDigits(line[:4]) && (line[4] == '-' || line[4] == '/') {
		end := strings.IndexAny(line, "\t ")
		if line[4] == '/' {
			// Go's log puts a space between date and time.
			if len(line) < 19 || line[10] != ' ' {
				return time.Time{}, 0, false, false
			}
			end = strings.IndexAny(line[11:], "\t ")
			if end >= 0 {
				end += 11
			}
		}
		if end < 0 {
			end = len(line)
		}
		stamp := line[:end]
		if line[4] == '/' {
			if t, err := time.ParseInLocation("2006/01/02 15:04:05.999999999", stamp, time.Local); err == nil {
				return t, 0, true, true
			}
			return time.Time{}, 0, false, false
		}
		if t, err := parseTime(stamp); err == nil {
			return t, 0, true, true
		}
		return time.Time{}, 0, false, false
	}
	if len(line) >= 8 && line[2] == ':' && line[5] == ':' && isDigits(line[:2]) && isDigits(line[3:5]) && isDigits(line[6:8]) {
		h, _ := strconv.Atoi(line[:2])
		m, _ := strconv.Atoi(line[3:5])
		s, _ := strconv.Atoi(line[6:8])
		if h > 23 || m > 59 || s > 60 {
			return time.Time{}, 0, false, false
		}
		rest := line[8:]
		var frac time.Duration
		if strings.HasPrefix(rest, ".") {
			n := 1
			for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
				n++
			}
			digits := rest[1:n]
			if digits == "" || len(digits) > 9 {
				return time.Time{}, 0, false, false
			}
			v, _ := strconv.Atoi(digits + strings.Repeat("0", 9-len(digits)))
			frac = time.Duration(v)
			rest = rest[n:]
		}
		if rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '[' {
			return time.Time{}, 0, false, false
		}
		return time.Time{}, time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second + frac, false, true
	}
	return time.Time{}, 0, false, false
}

// parseTime reads the recorder's and zap's timestamps, with or without a zone; no zone means local time.
func parseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	var err error
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999Z0700"} {
		var t time.Time
		if t, err = time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.ParseInLocation("2006-01-02T15:04:05.999999999", s, time.Local)
}

// family is a log and its logrotate siblings (.N and .N.gz), oldest first.
func family(path string) []string {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	des, _ := os.ReadDir(dir)
	byN := map[int]string{}
	for _, de := range des {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, base+".") {
			continue
		}
		suf := strings.TrimSuffix(strings.TrimPrefix(name, base+"."), ".gz")
		n, err := strconv.Atoi(suf)
		if err != nil || n <= 0 {
			continue
		}
		// A plain copy wins over its compressed twin mid-rotation.
		if old, ok := byN[n]; !ok || strings.HasSuffix(old, ".gz") {
			byN[n] = filepath.Join(dir, name)
		}
	}
	ns := make([]int, 0, len(byN))
	for n := range byN {
		ns = append(ns, n)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ns)))
	var out []string
	for _, n := range ns {
		out = append(out, byN[n])
	}
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		out = append(out, path)
	}
	return out
}

func openLog(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".gz") {
		return f, nil
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{gz, f}, nil
}

// readEntries streams one file's entries; fn returns false to stop. Untimed lines join the entry above.
func readEntries(path string, fileIdx int, fn func(e entry) bool) error {
	rc, err := openLog(path)
	if err != nil {
		return err
	}
	defer rc.Close()
	br := bufio.NewReaderSize(rc, 64*1024)
	var cur *entry
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if strings.IndexByte(line, 0x1b) >= 0 {
				line = ansi.ReplaceAllString(line, "")
			}
			line = strings.TrimRight(line, "\r\n")
			if at, tod, full, ok := parseStamp(line); ok {
				if cur != nil && !fn(*cur) {
					return nil
				}
				cur = &entry{at: at, tod: tod, full: full, file: fileIdx, text: line}
			} else if cur != nil {
				cur.text += "\n" + line
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if cur != nil {
		fn(*cur)
	}
	return nil
}

// timeOnly says whether a family's lines carry only a time of day, judged on its newest file.
func timeOnly(files []string) bool {
	for i := len(files) - 1; i >= 0; i-- {
		found, only := false, false
		_ = readEntries(files[i], i, func(e entry) bool {
			found, only = true, !e.full
			return false
		})
		if found {
			return only
		}
	}
	return false
}

// sliceReq asks for one call's lines of one log.
type sliceReq struct {
	from, to time.Time
	callID   string
	keep     func(text string) bool
	out      []entry
	datedBy  string
}

// rolloverDrop is how far a time of day must fall for the next line to be a new day.
const rolloverDrop = 5 * time.Minute

// timeOnlyLog is a time-only family loaded whole, each line counted in days from its first.
type timeOnlyLog struct {
	entries []entry
	mtimes  []time.Time
}

func loadTimeOnly(files []string) *timeOnlyLog {
	l := &timeOnlyLog{mtimes: make([]time.Time, len(files))}
	for i, f := range files {
		if st, err := os.Stat(f); err == nil {
			l.mtimes[i] = st.ModTime()
		}
		_ = readEntries(f, i, func(e entry) bool {
			if e.full {
				e.tod = time.Duration(e.at.Hour())*time.Hour + time.Duration(e.at.Minute())*time.Minute +
					time.Duration(e.at.Second())*time.Second + time.Duration(e.at.Nanosecond())
			}
			l.entries = append(l.entries, e)
			return true
		})
	}
	day := 0
	for i := range l.entries {
		if i > 0 && l.entries[i].tod < l.entries[i-1].tod-rolloverDrop {
			day++
		}
		l.entries[i].day = day
	}
	return l
}

func atDay(base time.Time, day int, tod time.Duration) time.Time {
	y, m, d := base.Date()
	return time.Date(y, m, d+day, 0, 0, 0, 0, base.Location()).Add(tod)
}

func midnight(t time.Time) time.Time {
	y, m, d := t.In(time.Local).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// distance is how far t lies outside [from, to].
func distance(t, from, to time.Time) time.Duration {
	switch {
	case t.Before(from):
		return from.Sub(t)
	case t.After(to):
		return t.Sub(to)
	}
	return 0
}

// slice dates the family around one call and keeps the lines in its window.
//
// A line naming the call pins the date: those logs can be silent for days, so counting
// midnights alone could put a whole slice on the wrong day. Without one, the newest file's
// time dates its last line.
func (l *timeOnlyLog) slice(r *sliceReq) {
	if len(l.entries) == 0 {
		return
	}
	var base time.Time
	anchor := -1
	if usableID(r.callID) {
		for i, e := range l.entries {
			if strings.Contains(e.text, r.callID) {
				anchor = i
				break
			}
		}
	}
	if anchor >= 0 {
		a := l.entries[anchor]
		best := time.Duration(-1)
		for _, off := range []int{-1, 0, 1} {
			d := midnight(r.from).AddDate(0, 0, off)
			if dist := distance(d.Add(a.tod), r.from, r.to); best < 0 || dist < best {
				best, base = dist, d.AddDate(0, 0, -a.day)
			}
		}
		r.datedBy = "call id"
	} else {
		last := l.entries[len(l.entries)-1]
		mt := l.mtimes[last.file]
		if mt.IsZero() {
			return
		}
		d := midnight(mt)
		if last.tod > mt.Sub(d)+rolloverDrop {
			d = d.AddDate(0, 0, -1)
		}
		base = d.AddDate(0, 0, -last.day)
		r.datedBy = "file time"
	}
	for _, e := range l.entries {
		at := atDay(base, e.day, e.tod)
		if at.Before(r.from) || at.After(r.to) {
			continue
		}
		if r.keep != nil && !r.keep(e.text) {
			continue
		}
		e.at, e.full = at, true
		r.out = append(r.out, e)
	}
}

// usableID is a call id specific enough to find a call's lines by.
func usableID(id string) bool {
	return len(id) >= 8 && id != "unplaced"
}

// lateSlack is how far past the last window a timestamped log is read before stopping.
const lateSlack = 10 * time.Minute

// sliceFull reads a timestamped family once for every request.
func sliceFull(files []string, reqs []*sliceReq) {
	if len(reqs) == 0 {
		return
	}
	minFrom, maxTo := reqs[0].from, reqs[0].to
	for _, r := range reqs {
		if r.from.Before(minFrom) {
			minFrom = r.from
		}
		if r.to.After(maxTo) {
			maxTo = r.to
		}
		r.datedBy = "timestamp"
	}
	stop := false
	for i, f := range files {
		if stop {
			return
		}
		// Written last before any window opened: nothing in it can fall inside one.
		if st, err := os.Stat(f); err == nil && st.ModTime().Before(minFrom) {
			continue
		}
		_ = readEntries(f, i, func(e entry) bool {
			if !e.full {
				return true
			}
			if e.at.After(maxTo.Add(lateSlack)) {
				stop = true
				return false
			}
			for _, r := range reqs {
				if e.at.Before(r.from) || e.at.After(r.to) {
					continue
				}
				if r.keep != nil && !r.keep(e.text) {
					continue
				}
				r.out = append(r.out, e)
			}
			return true
		})
	}
}

// karmaxKeep keeps the brain's own lines: those naming the call and the voice package's.
func karmaxKeep(callID string) func(string) bool {
	return func(text string) bool {
		first, _, _ := strings.Cut(text, "\n")
		if usableID(callID) && strings.Contains(first, callID) {
			return true
		}
		if strings.HasPrefix(first, "{") {
			var j struct {
				Msg string `json:"msg"`
			}
			return json.Unmarshal([]byte(first), &j) == nil && strings.HasPrefix(j.Msg, "voice")
		}
		return strings.Contains(first, "\tvoice")
	}
}

// toolUse is one "the brain used tools" line from the brain's log.
type toolUse struct {
	at    time.Time
	tools []string
}

const toolsMsg = "voice: the brain used tools"

func toolUses(es []entry) []toolUse {
	var out []toolUse
	for _, e := range es {
		first, _, _ := strings.Cut(e.text, "\n")
		if !strings.Contains(first, toolsMsg) {
			continue
		}
		raw := first
		if !strings.HasPrefix(first, "{") {
			i := strings.Index(first, toolsMsg)
			j := strings.Index(first[i:], "{")
			if j < 0 {
				continue
			}
			raw = first[i+j:]
		}
		var f struct {
			Tools []string `json:"tools"`
		}
		if json.Unmarshal([]byte(raw), &f) != nil || len(f.Tools) == 0 {
			continue
		}
		out = append(out, toolUse{at: e.at, tools: f.Tools})
	}
	return out
}

func joinEntries(es []entry) string {
	var b strings.Builder
	for _, e := range es {
		b.WriteString(e.text)
		b.WriteByte('\n')
	}
	return b.String()
}
