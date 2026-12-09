package callarchive

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// recording is one recorder folder: <root>/<YYYY-MM-DD>/<HHMMSS>_<callID>/.
type recording struct {
	dir        string
	date, hms  string
	meta       map[string]any
	callID     string
	key        string
	start, end time.Time
	provider   string
	size       int64
}

func (r *recording) metaStr(k string) string {
	s, _ := r.meta[k].(string)
	return strings.TrimSpace(s)
}

func (r *recording) metaNum(k string) float64 {
	f, _ := r.meta[k].(float64)
	return f
}

var (
	dayDir  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	callDir = regexp.MustCompile(`^(\d{6})_(.+)$`)
)

// callKey identifies a call across sources and sweeps; a recorder names a call
// it never placed "unplaced", so those are told apart by when they started.
func callKey(callID, date, hms string) string {
	if callID == "" || callID == "unplaced" {
		return fmt.Sprintf("unplaced-%s%s", strings.ReplaceAll(date, "-", ""), hms)
	}
	return callID
}

// scanSources finds every finished recording; a folder written to within settle, or whose
// meta.json does not parse yet, is counted as pending and left for a later sweep.
func scanSources(roots []string, now time.Time, settle time.Duration) (recs []*recording, pending int) {
	for _, root := range roots {
		days, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, d := range days {
			if !d.IsDir() || !dayDir.MatchString(d.Name()) {
				continue
			}
			calls, err := os.ReadDir(filepath.Join(root, d.Name()))
			if err != nil {
				continue
			}
			for _, c := range calls {
				m := callDir.FindStringSubmatch(c.Name())
				if !c.IsDir() || m == nil {
					continue
				}
				dir := filepath.Join(root, d.Name(), c.Name())
				if _, err := os.Stat(filepath.Join(dir, "meta.json")); err != nil {
					continue
				}
				r, ok := readRecording(dir, d.Name(), m[1], m[2], now, settle)
				if !ok {
					pending++
					continue
				}
				recs = append(recs, r)
			}
		}
	}
	return recs, pending
}

func readRecording(dir, date, hms, folderID string, now time.Time, settle time.Duration) (*recording, bool) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	r := &recording{dir: dir, date: date, hms: hms}
	var newest time.Time
	for _, f := range files {
		info, err := f.Info()
		if err != nil || info.IsDir() {
			continue
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if strings.HasSuffix(f.Name(), ".wav") {
			r.size += info.Size()
		}
	}
	if now.Sub(newest) < settle {
		return nil, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil || json.Unmarshal(raw, &r.meta) != nil {
		return nil, false
	}
	r.callID = r.metaStr("call_id")
	if r.callID == "" {
		r.callID = folderID
	}
	r.key = callKey(r.callID, date, hms)
	r.provider = strings.ToLower(r.metaStr("provider"))
	if t, err := parseTime(r.metaStr("started_at")); err == nil {
		r.start = t
	} else if t, err := time.ParseInLocation("2006-01-02 150405", date+" "+hms, time.Local); err == nil {
		r.start = t
	}
	if t, err := parseTime(r.metaStr("ended_at")); err == nil {
		r.end = t
	} else {
		r.end = r.start.Add(time.Duration(r.metaNum("duration_s") * float64(time.Second)))
	}
	if r.end.Before(r.start) {
		r.end = r.start
	}
	return r, true
}

// route names how a call was carried, and which configured logs belong to it.
func route(provider string) (label, logKey string) {
	switch provider {
	case "", "whatsapp", "wacli":
		return "whatsapp", "whatsapp"
	case "phone":
		return "landline", "phone"
	}
	return safeName(provider), provider
}

// dedupe keeps one recording per call, the one with the most audio, and lists where each came from.
func dedupe(recs []*recording) (out []*recording, sources map[string][]string) {
	sources = map[string][]string{}
	best := map[string]*recording{}
	for _, r := range recs {
		sources[r.key] = append(sources[r.key], r.dir)
		if b, ok := best[r.key]; !ok || r.size > b.size {
			if !ok {
				out = append(out, r)
			}
			best[r.key] = r
		}
	}
	for i, r := range out {
		out[i] = best[r.key]
	}
	return out, sources
}

// safeName keeps a call id usable as part of a folder name.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '@', r == '-':
			return r
		}
		return '_'
	}, s)
	s = strings.TrimLeft(s, ".")
	if len(s) > 128 {
		s = s[:128]
	}
	if s == "" {
		return "unknown"
	}
	return s
}

// missedCall is an incoming landline call that rang and was never answered.
type missedCall struct {
	id         string
	rang, over time.Time
	state      string
}

var (
	stdLine     = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? (.*)$`)
	phoneEvent  = regexp.MustCompile(`^call: incoming (ringing|connected|ended|failed)\s*$`)
	phoneCallID = regexp.MustCompile(`^incoming call (\S+): `)
)

// missedPhoneCalls reads the landline daemon's log for incoming calls that rang and
// ended with no "connected" between. Only timestamped lines count.
func missedPhoneCalls(files []string) []missedCall {
	var out []missedCall
	var open *missedCall
	connected := false
	var lastID string
	var lastIDAt time.Time
	for i, f := range files {
		_ = readEntries(f, i, func(e entry) bool {
			if !e.full {
				return true
			}
			first, _, _ := strings.Cut(e.text, "\n")
			sm := stdLine.FindStringSubmatch(first)
			if sm == nil {
				return true
			}
			msg := sm[1]
			if m := phoneCallID.FindStringSubmatch(msg); m != nil {
				lastID, lastIDAt = m[1], e.at
				return true
			}
			m := phoneEvent.FindStringSubmatch(msg)
			if m == nil {
				return true
			}
			switch m[1] {
			case "ringing":
				open, connected = &missedCall{rang: e.at}, false
				if lastID != "" && e.at.Sub(lastIDAt) >= 0 && e.at.Sub(lastIDAt) < 10*time.Second {
					open.id = lastID
				}
				lastID = ""
			case "connected":
				connected = true
			case "ended", "failed":
				if open != nil && !connected {
					open.over, open.state = e.at, m[1]
					out = append(out, *open)
				}
				open = nil
			}
			return true
		})
	}
	return out
}

func (m missedCall) key() string {
	if m.id != "" {
		return safeName(m.id)
	}
	return "missed-" + m.rang.Format("20060102-150405")
}
