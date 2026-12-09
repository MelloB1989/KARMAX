// Package callarchive keeps a permanent record of every voice call: both sides' audio,
// a transcript and the services' logs, copied from the call recorders' folders.
package callarchive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/config"
)

// Config is where calls come from and go to.
type Config struct {
	Dir     string
	Sources []string
	FFmpeg  string
	// Logs are log files by route key: "karmax" for every call, else a provider ("phone", "whatsapp").
	Logs map[string][]string
	// Label names the assistant in transcripts.
	Label string
}

// Enabled is whether an archive is configured.
func (c Config) Enabled() bool { return strings.TrimSpace(c.Dir) != "" }

// FromConfig reads the archive block; the assistant is named as the voice names itself.
func FromConfig(c *config.KarmaxConfig) Config {
	if c == nil {
		return Config{}
	}
	ca := c.CallArchive
	label := strings.TrimSpace(c.Voice.Name)
	if label == "" {
		label = "Assistant"
	}
	return Config{
		Dir: ca.Dir, Sources: ca.Sources, FFmpeg: ca.FFmpeg, Label: label,
		Logs: map[string][]string{"karmax": ca.Logs.Karmax, "phone": ca.Logs.Phone, "whatsapp": ca.Logs.WhatsApp},
	}
}

const (
	// settle is how long a recorder folder must sit unwritten before it is read.
	settle       = 10 * time.Second
	windowBefore = 10 * time.Second
	windowAfter  = 30 * time.Second
	// overlapSlack is how close a missed ring may sit to a recording and still be that call.
	overlapSlack = 5 * time.Second
	// missedSettle is how long after a ring ends before it is filed as missed.
	missedSettle = time.Minute
	indexFile    = "index.jsonl"
	lockFile     = ".lock"
	tmpPrefix    = ".tmp-"
)

// Result counts one sweep.
type Result struct {
	Archived, Already, Missed, Failed, Pending int
	Errors                                     []error
}

// Archiver sweeps recordings into the archive.
type Archiver struct {
	cfg    Config
	log    *zap.Logger
	encode Encoder
	now    func() time.Time
	nudges chan struct{}
}

// New makes an archiver; the encoder is ffmpeg unless replaced.
func New(cfg Config, log *zap.Logger) *Archiver {
	if log == nil {
		log = zap.NewNop()
	}
	if strings.TrimSpace(cfg.FFmpeg) == "" {
		cfg.FFmpeg = "ffmpeg"
	}
	if strings.TrimSpace(cfg.Label) == "" {
		cfg.Label = "Assistant"
	}
	return &Archiver{cfg: cfg, log: log, encode: FFmpegEncoder(cfg.FFmpeg), now: time.Now, nudges: make(chan struct{}, 1)}
}

// SetEncoder replaces the encoder, for tests.
func (a *Archiver) SetEncoder(e Encoder) { a.encode = e }

// SweepOptions tunes one sweep.
type SweepOptions struct {
	DryRun bool
	// LockWait is how long to wait for another sweep to finish.
	LockWait time.Duration
}

// job is one call to archive.
type job struct {
	key, callID, route, direction string
	date, hms                     string
	start, end                    time.Time
	rec                           *recording
	sources                       []string
	missed                        *missedCall
	logs                          []*logSlice
}

type logSlice struct {
	name  string
	path  string
	files []string
	req   *sliceReq
}

// Sweep archives every finished call not yet archived. It is safe to run again at any time.
func (a *Archiver) Sweep(ctx context.Context, opt SweepOptions) (Result, error) {
	var res Result
	if !a.cfg.Enabled() {
		return res, errors.New("call archive is not configured")
	}
	if !opt.DryRun {
		if err := os.MkdirAll(a.cfg.Dir, 0o700); err != nil {
			return res, err
		}
	}
	if _, err := os.Stat(a.cfg.Dir); err == nil {
		unlock, err := lockDir(ctx, a.cfg.Dir, opt.LockWait)
		if err != nil {
			return res, err
		}
		defer unlock()
	}
	if !opt.DryRun {
		a.clearTemp()
	}
	done, err := a.archived(!opt.DryRun)
	if err != nil {
		return res, err
	}

	recs, pending := scanSources(a.cfg.Sources, a.now(), settle)
	res.Pending = pending
	recs, sources := dedupe(recs)
	var jobs []*job
	for _, r := range recs {
		if _, ok := done[r.key]; ok {
			res.Already++
			continue
		}
		label, logKey := route(r.provider)
		j := &job{key: r.key, callID: r.callID, route: label, direction: cmpStr(r.metaStr("direction"), "unknown"),
			date: r.date, hms: r.hms, start: r.start, end: r.end, rec: r, sources: sources[r.key]}
		a.addSlices(j, logKey)
		jobs = append(jobs, j)
	}
	missed, waiting := a.missed(recs, done)
	res.Pending += waiting
	for _, m := range missed {
		if _, ok := done[m.key()]; ok {
			res.Already++
			continue
		}
		j := &job{key: m.key(), callID: m.key(), route: "landline", direction: "incoming",
			date: m.rang.Format("2006-01-02"), hms: m.rang.Format("150405"), start: m.rang, end: m.over, missed: &m}
		a.addSlices(j, "phone")
		jobs = append(jobs, j)
	}
	if opt.DryRun {
		for _, j := range jobs {
			if j.missed != nil {
				res.Missed++
			} else {
				res.Archived++
			}
		}
		return res, nil
	}
	a.sliceAll(jobs)
	for _, j := range jobs {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if err := a.archive(ctx, j); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Errorf("%s: %w", j.key, err))
			a.log.Warn("call archive: a call could not be archived; it is retried next sweep",
				zap.String("call_id", j.callID), zap.Error(err))
			continue
		}
		if j.missed != nil {
			res.Missed++
		} else {
			res.Archived++
		}
	}
	return res, nil
}

func cmpStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// missed is the landline calls that rang unanswered and left no recording, in the sources or the archive;
// a ring that only just ended is counted as waiting, since its recording may still be settling.
func (a *Archiver) missed(recs []*recording, done map[string]archivedCall) (out []missedCall, waiting int) {
	var files []string
	seen := map[string]bool{}
	for _, p := range a.cfg.Logs["phone"] {
		fam := family(p)
		if len(fam) == 0 || seen[p] || timeOnly(fam) {
			continue
		}
		seen[p] = true
		files = append(files, fam...)
	}
	type known struct {
		id    string
		start time.Time
	}
	var calls []known
	for _, r := range recs {
		if label, _ := route(r.provider); label == "landline" {
			calls = append(calls, known{r.callID, r.start})
		}
	}
	for _, c := range done {
		if c.route == "landline" && !c.missed {
			calls = append(calls, known{c.callID, c.start})
		}
	}
	now := a.now()
	for _, m := range missedPhoneCalls(files) {
		recorded := false
		for _, c := range calls {
			if (m.id != "" && safeName(m.id) == safeName(c.id)) ||
				(!c.start.IsZero() && !c.start.Before(m.rang.Add(-overlapSlack)) && !c.start.After(m.over.Add(overlapSlack))) {
				recorded = true
				break
			}
		}
		switch {
		case recorded:
		case now.Sub(m.over) < missedSettle:
			waiting++
		default:
			out = append(out, m)
		}
	}
	return out, waiting
}

// addSlices asks for the brain's log and the route's own logs over the call's window.
func (a *Archiver) addSlices(j *job, logKey string) {
	from, to := j.start.Add(-windowBefore), j.end.Add(windowAfter)
	names := map[string]int{}
	seen := map[string]bool{}
	add := func(path string, keep func(string) bool) {
		if seen[path] {
			return
		}
		seen[path] = true
		name := filepath.Base(path)
		if n := names[name]; n > 0 {
			name = fmt.Sprintf("%s-%d", name, n+1)
		}
		names[filepath.Base(path)]++
		j.logs = append(j.logs, &logSlice{name: name, path: path,
			req: &sliceReq{from: from, to: to, callID: j.callID, keep: keep}})
	}
	for _, p := range a.cfg.Logs["karmax"] {
		add(p, karmaxKeep(j.callID))
	}
	for _, p := range a.cfg.Logs[logKey] {
		add(p, nil)
	}
}

// sliceAll reads each log once for every call that wants it.
func (a *Archiver) sliceAll(jobs []*job) {
	byPath := map[string][]*logSlice{}
	var paths []string
	for _, j := range jobs {
		for _, s := range j.logs {
			if _, ok := byPath[s.path]; !ok {
				paths = append(paths, s.path)
			}
			byPath[s.path] = append(byPath[s.path], s)
		}
	}
	for _, p := range paths {
		fam := family(p)
		slices := byPath[p]
		for _, s := range slices {
			s.files = fam
		}
		if len(fam) == 0 {
			continue
		}
		if timeOnly(fam) {
			l := loadTimeOnly(fam)
			for _, s := range slices {
				l.slice(s.req)
			}
			continue
		}
		reqs := make([]*sliceReq, len(slices))
		for i, s := range slices {
			reqs[i] = s.req
		}
		sliceFull(fam, reqs)
	}
}

// archive writes one call's folder in a temporary place inside the archive, then renames it in.
func (a *Archiver) archive(ctx context.Context, j *job) (err error) {
	tmp, err := os.MkdirTemp(a.cfg.Dir, tmpPrefix)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()
	rec := map[string]any{
		"key": j.key, "call_id": j.callID, "route": j.route, "direction": j.direction,
		"date": j.date, "time": hmsColon(j.hms),
		"started_at": j.start.Format(time.RFC3339Nano), "ended_at": j.end.Format(time.RFC3339Nano),
		"duration_s":  round2(j.end.Sub(j.start).Seconds()),
		"archived_at": a.now().Format(time.RFC3339),
	}
	logInfo := map[string]any{}
	var logFiles []string
	if err := os.MkdirAll(filepath.Join(tmp, "logs"), 0o700); err != nil {
		return err
	}
	var brainLog []entry
	for _, s := range j.logs {
		logFiles = append(logFiles, s.files...)
		if len(s.files) == 0 {
			logInfo[s.name] = map[string]any{"lines": 0, "note": "log not found"}
			continue
		}
		logInfo[s.name] = map[string]any{"lines": len(s.req.out), "dated_by": s.req.datedBy}
		if contains(a.cfg.Logs["karmax"], s.path) {
			brainLog = append(brainLog, s.req.out...)
		}
		if len(s.req.out) == 0 {
			continue
		}
		if err := os.WriteFile(filepath.Join(tmp, "logs", s.name), []byte(joinEntries(s.req.out)), 0o600); err != nil {
			return err
		}
	}
	rec["logs"] = logInfo
	src := map[string]any{"logs": logFiles}

	if j.missed != nil {
		rec["missed"] = true
		rec["answered"] = false
		rec["outcome"] = "missed"
		rec["peer"] = ""
		rec["ring_seconds"] = round2(j.end.Sub(j.start).Seconds())
		rec["line_state"] = j.missed.state
		rec["note"] = "the landline log does not carry the number of a call nobody answered"
		rec["sources"] = src
		return a.commit(tmp, j, rec)
	}

	r := j.rec
	src["recording"] = j.sources
	rec["sources"] = src
	for _, name := range []string{"meta.json", "events.jsonl"} {
		if err := copyFile(filepath.Join(r.dir, name), filepath.Join(tmp, name)); err != nil && !(name == "events.jsonl" && os.IsNotExist(err)) {
			return err
		}
	}
	evs, _ := readEvents(filepath.Join(r.dir, "events.jsonl"))
	picked := answered(evs)
	outcome := cmpStr(r.metaStr("outcome"), "unknown")
	if !picked {
		outcome += " (not answered)"
	}
	h := header{date: j.date, hms: hmsColon(j.hms), route: j.route, direction: j.direction,
		peer: r.metaStr("peer"), peerName: peerName(evs), outcome: outcome, callID: j.callID,
		duration: r.end.Sub(r.start).Seconds()}
	if d := r.metaNum("duration_s"); d > 0 {
		h.duration = d
	}
	rec["peer"], rec["peer_name"], rec["outcome"], rec["answered"] = h.peer, h.peerName, outcome, picked
	rec["duration_s"] = round2(h.duration)
	rec["meta"] = r.meta

	caller, cerr := openTrack(filepath.Join(r.dir, "caller.wav"))
	assistant, aerr := openTrack(filepath.Join(r.dir, "karmax.wav"))
	var notes []string
	if cerr != nil {
		caller = track{}
		notes = append(notes, "caller track unreadable: "+cerr.Error())
	}
	if aerr != nil {
		assistant = track{}
		notes = append(notes, "assistant track unreadable: "+aerr.Error())
	}
	hasAudio := caller.n > 0 || assistant.n > 0
	rec["audio_seconds"] = 0.0
	rec["audio"] = ""
	if hasAudio {
		secs, err := encodeTracks(ctx, a.encode, caller, assistant, filepath.Join(tmp, "audio.ogg"))
		if err != nil {
			return err
		}
		rec["audio_seconds"], rec["audio"] = round2(secs), "audio.ogg"
		rec["audio_channels"] = map[string]string{"left": "caller", "right": a.cfg.Label}
	} else {
		notes = append(notes, "no audio was recorded")
	}
	if len(notes) > 0 {
		rec["notes"] = notes
	}

	body, n := renderLines(buildTranscript(evs, toolUses(brainLog)), r.start, a.cfg.Label)
	rec["transcript_lines"] = n
	if err := os.WriteFile(filepath.Join(tmp, "transcript.md"), []byte(renderTranscript(h, body, a.cfg.Label, hasAudio)), 0o600); err != nil {
		return err
	}
	return a.commit(tmp, j, rec)
}

// commit writes call.json, renames the folder into place and indexes it.
func (a *Archiver) commit(tmp string, j *job, rec map[string]any) error {
	day := filepath.Join(a.cfg.Dir, j.date)
	if err := os.MkdirAll(day, 0o700); err != nil {
		return err
	}
	// Clipped so the name stays under the usual 255-byte limit.
	base := fmt.Sprintf("%s_%s_%s_%s", j.hms, clip(safeName(j.route), 32), clip(safeName(j.direction), 32), safeName(j.callID))
	final := filepath.Join(day, base)
	for n := 2; ; n++ {
		_, err := os.Lstat(final)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return err
		}
		final = filepath.Join(day, fmt.Sprintf("%s-%d", base, n))
	}
	rel, _ := filepath.Rel(a.cfg.Dir, final)
	rec["dir"] = rel
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, "call.json"), append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	if err := appendIndex(a.cfg.Dir, indexOf(rec)); err != nil {
		// The folder is in place; the next sweep restores its index line.
		a.log.Warn("call archive: could not index a call", zap.String("dir", rel), zap.Error(err))
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func round2(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }

func hmsColon(hms string) string {
	if len(hms) != 6 {
		return hms
	}
	return hms[0:2] + ":" + hms[2:4] + ":" + hms[4:6]
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// clearTemp removes folders a crashed sweep left half-written; the lock is held, so none is live.
func (a *Archiver) clearTemp() {
	des, _ := os.ReadDir(a.cfg.Dir)
	for _, de := range des {
		if de.IsDir() && strings.HasPrefix(de.Name(), tmpPrefix) {
			_ = os.RemoveAll(filepath.Join(a.cfg.Dir, de.Name()))
		}
	}
}

// archivedCall is what a sweep needs to know of a call already archived.
type archivedCall struct {
	dir, callID, route string
	start              time.Time
	missed             bool
}

// archived is the calls already in the archive by key. The folders are the truth: a
// folder whose index line was lost between rename and append gets it back when repair is set.
func (a *Archiver) archived(repair bool) (map[string]archivedCall, error) {
	done := map[string]archivedCall{}
	indexed := map[string]bool{}
	entries, err := ReadIndex(a.cfg.Dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		indexed[e.Dir] = true
	}
	days, _ := os.ReadDir(a.cfg.Dir)
	for _, d := range days {
		if !d.IsDir() || !dayDir.MatchString(d.Name()) {
			continue
		}
		calls, _ := os.ReadDir(filepath.Join(a.cfg.Dir, d.Name()))
		for _, c := range calls {
			if !c.IsDir() {
				continue
			}
			rel := filepath.Join(d.Name(), c.Name())
			raw, err := os.ReadFile(filepath.Join(a.cfg.Dir, rel, "call.json"))
			if err != nil {
				continue
			}
			var rec map[string]any
			if json.Unmarshal(raw, &rec) != nil {
				continue
			}
			key, _ := rec["key"].(string)
			if key == "" {
				key, _ = rec["call_id"].(string)
			}
			if key == "" {
				continue
			}
			c := archivedCall{dir: rel}
			c.callID, _ = rec["call_id"].(string)
			c.route, _ = rec["route"].(string)
			c.missed, _ = rec["missed"].(bool)
			if st, _ := rec["started_at"].(string); st != "" {
				c.start, _ = parseTime(st)
			}
			done[key] = c
			if repair && !indexed[rel] {
				rec["dir"] = rel
				if err := appendIndex(a.cfg.Dir, indexOf(rec)); err == nil {
					a.log.Info("call archive: restored a missing index line", zap.String("dir", rel))
				}
			}
		}
	}
	return done, nil
}

// IndexEntry is one line of index.jsonl.
type IndexEntry struct {
	Key        string  `json:"key"`
	CallID     string  `json:"call_id"`
	Date       string  `json:"date"`
	Time       string  `json:"time"`
	StartedAt  string  `json:"started_at"`
	Route      string  `json:"route"`
	Direction  string  `json:"direction"`
	Peer       string  `json:"peer"`
	PeerName   string  `json:"peer_name,omitempty"`
	DurationS  float64 `json:"duration_s"`
	Outcome    string  `json:"outcome"`
	Answered   bool    `json:"answered"`
	Missed     bool    `json:"missed,omitempty"`
	Dir        string  `json:"dir"`
	ArchivedAt string  `json:"archived_at"`
}

func indexOf(rec map[string]any) IndexEntry {
	s := func(k string) string { v, _ := rec[k].(string); return v }
	f, _ := rec["duration_s"].(float64)
	ans, _ := rec["answered"].(bool)
	missed, _ := rec["missed"].(bool)
	return IndexEntry{Key: s("key"), CallID: s("call_id"), Date: s("date"), Time: s("time"), StartedAt: s("started_at"),
		Route: s("route"), Direction: s("direction"), Peer: s("peer"), PeerName: s("peer_name"), DurationS: f,
		Outcome: s("outcome"), Answered: ans, Missed: missed, Dir: s("dir"), ArchivedAt: s("archived_at")}
}

func appendIndex(dir string, e IndexEntry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, indexFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// ReadIndex reads the archive's index, newest first, one entry per folder.
func ReadIndex(dir string) ([]IndexEntry, error) {
	raw, err := os.ReadFile(filepath.Join(dir, indexFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	byDir := map[string]IndexEntry{}
	for _, line := range strings.Split(string(raw), "\n") {
		var e IndexEntry
		if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &e) != nil || e.Dir == "" {
			continue
		}
		byDir[e.Dir] = e
	}
	out := make([]IndexEntry, 0, len(byDir))
	for _, e := range byDir {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date+out[i].Time != out[j].Date+out[j].Time {
			return out[i].Date+out[i].Time > out[j].Date+out[j].Time
		}
		return out[i].Dir > out[j].Dir
	})
	return out, nil
}

// Find is the indexed calls whose id starts with prefix.
func Find(dir, prefix string) ([]IndexEntry, error) {
	all, err := ReadIndex(dir)
	if err != nil {
		return nil, err
	}
	var out []IndexEntry
	for _, e := range all {
		if strings.HasPrefix(e.CallID, prefix) || strings.HasPrefix(e.Key, prefix) {
			out = append(out, e)
		}
	}
	return out, nil
}

// FormatDuration is a call length for people.
func FormatDuration(s float64) string { return formatDuration(s) }

// Run sweeps soon after start, every quarter hour, and after each Nudge, until ctx ends.
func (a *Archiver) Run(ctx context.Context) {
	first := time.NewTimer(startDelay)
	defer first.Stop()
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		case <-tick.C:
		case <-a.nudges:
		}
		a.sweepLogged(ctx)
	}
}

const (
	startDelay = 30 * time.Second
	sweepEvery = 15 * time.Minute
)

// nudgeAfter is when sweeps follow a call's end: soon, and again in case the recorder was slow to close.
var nudgeAfter = []time.Duration{20 * time.Second, 2 * time.Minute}

// Nudge asks for sweeps shortly after a call ended.
func (a *Archiver) Nudge() {
	if a == nil {
		return
	}
	for _, d := range nudgeAfter {
		time.AfterFunc(d, func() {
			select {
			case a.nudges <- struct{}{}:
			default:
			}
		})
	}
}

func (a *Archiver) sweepLogged(ctx context.Context) {
	res, err := a.Sweep(ctx, SweepOptions{LockWait: time.Minute})
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("call archive: sweep failed", zap.Error(err))
		}
		return
	}
	if res.Archived+res.Missed+res.Failed > 0 {
		a.log.Info("call archive: swept", zap.Int("archived", res.Archived), zap.Int("missed", res.Missed),
			zap.Int("failed", res.Failed), zap.Int("already", res.Already))
	}
}

// ErrBusy is another sweep holding the archive past the wait.
var ErrBusy = errors.New("another call archive sweep is running")
