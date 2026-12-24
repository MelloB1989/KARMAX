// Package sessionconsult reads what the operator's Claude Code sessions know, and asks an idle one only through a tool-less fork.
package sessionconsult

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
)

// Statuses a session can be in.
const (
	StatusIdle  = "idle"
	StatusBusy  = "busy"
	StatusEnded = "ended"
)

// Session is one of the operator's Claude Code sessions.
type Session struct {
	ID     string    `json:"session"`
	Name   string    `json:"name,omitempty"`
	Title  string    `json:"title,omitempty"`
	Cwd    string    `json:"cwd,omitempty"`
	Repo   string    `json:"repo,omitempty"`
	Branch string    `json:"branch,omitempty"`
	Status string    `json:"status"`
	Live   bool      `json:"live"`
	Last   time.Time `json:"last_activity"`
	// Asks are the last few things he typed in it, for choosing it.
	Asks []string `json:"recent_asks,omitempty"`

	pid        int
	transcript string
	copies     []string // the other files of its name, with Config.Copies
	tail       chatlog.Tail
}

// Config says where sessions live. Zero values take the defaults.
type Config struct {
	ClaudeDir string // ~/.claude
	DeskState string // fleetd's desk.json; "" when there is no desk
	// Exclude are directories whose sessions are KARMAX's own, not his.
	Exclude   []string
	Recent    time.Duration // how long an ended session still counts (12h)
	MaxListed int           // sessions listed (12)
	TailBytes int64         // how much of a transcript is read (256 KiB)
	Alive     func(pid int) bool
	Now       func() time.Time
	// Copies lists a session by its newest transcript and keeps the others of
	// its name (see Session.Transcripts), as one that went on in another
	// directory has several. Without it any one of them is taken.
	Copies bool
	// Cache, when set, spares a List what an earlier one read.
	Cache *Cache
}

func (c Config) withDefaults() Config {
	if c.ClaudeDir == "" {
		home, _ := os.UserHomeDir()
		c.ClaudeDir = filepath.Join(home, ".claude")
	}
	if c.Recent <= 0 {
		c.Recent = 12 * time.Hour
	}
	if c.MaxListed <= 0 {
		c.MaxListed = 12
	}
	if c.TailBytes <= 0 {
		c.TailBytes = 256 << 10
	}
	if c.Alive == nil {
		c.Alive = procAlive
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

func procAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}

// liveRecord is ~/.claude/sessions/<pid>.json.
type liveRecord struct {
	PID        int    `json:"pid"`
	Entrypoint string `json:"entrypoint"`
	SessionID  string `json:"sessionId"`
	Cwd        string `json:"cwd"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	UpdatedAt  int64  `json:"updatedAt"`
}

// List returns his live sessions and the ones that ended lately, most recent first.
func List(c Config) []Session {
	c = c.withDefaults()
	c.Cache.begin()
	defer c.Cache.end()
	paths, copies := transcripts(c)
	live := liveSessions(c)
	byID := map[string]bool{}
	var cands []Session
	for _, s := range live {
		byID[s.ID] = true
		s.transcript, s.copies = paths[s.ID], copies[s.ID]
		cands = append(cands, s)
	}
	cutoff := c.Now().Add(-c.Recent)
	var ended []Session
	for id, f := range paths {
		if byID[id] {
			continue
		}
		info, err := os.Stat(f)
		if err != nil || info.ModTime().Before(cutoff) || programmatic(c.Cache.entrypoint(f, info)) {
			continue
		}
		ended = append(ended, Session{ID: id, Status: StatusEnded, Last: info.ModTime(), transcript: f, copies: copies[id]})
	}
	sort.Slice(ended, func(i, j int) bool { return ended[i].Last.After(ended[j].Last) })
	cands = append(cands, ended...)

	desk := deskNames(c.DeskState)
	var out []Session
	for _, s := range cands {
		if len(out) >= c.MaxListed {
			break
		}
		if s.transcript != "" {
			if t, ok := c.Cache.tail(s.transcript, c.TailBytes); ok {
				s.tail = t
			}
		}
		if s.Cwd == "" {
			s.Cwd = s.tail.Cwd
		}
		if excluded(s.Cwd, c.Exclude) || programmatic(s.tail.Entrypoint) {
			continue
		}
		s.Title, s.Branch = s.tail.Title, s.tail.Branch
		if s.tail.Last.After(s.Last) {
			s.Last = s.tail.Last
		}
		if n := desk[s.ID]; n != "" {
			s.Name = n
		}
		s.Repo = repoOf(s.Cwd)
		s.Asks = recentAsks(s.tail, 3)
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Live != out[j].Live {
			return out[i].Live
		}
		return out[i].Last.After(out[j].Last)
	})
	return out
}

func liveSessions(c Config) []Session {
	files, _ := filepath.Glob(filepath.Join(c.ClaudeDir, "sessions", "*.json"))
	var out []Session
	for _, f := range files {
		rec, ok := readLive(f)
		if !ok || !c.Alive(rec.PID) || programmatic(rec.Entrypoint) {
			continue
		}
		out = append(out, Session{
			ID: rec.SessionID, Name: rec.Name, Cwd: rec.Cwd, Status: normStatus(rec.Status),
			Live: true, Last: time.UnixMilli(rec.UpdatedAt), pid: rec.PID,
		})
	}
	return out
}

func readLive(path string) (liveRecord, bool) {
	var rec liveRecord
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.SessionID == "" || strings.ContainsAny(rec.SessionID, `/\.`) {
		return rec, false
	}
	return rec, true
}

// Fresh re-reads a live session's status from its own record, for the check right before asking it.
func Fresh(c Config, s Session) (status string, alive bool) {
	c = c.withDefaults()
	rec, ok := readLive(filepath.Join(c.ClaudeDir, "sessions", strconv.Itoa(s.pid)+".json"))
	if !ok || rec.SessionID != s.ID || !c.Alive(rec.PID) {
		return StatusEnded, false
	}
	return normStatus(rec.Status), true
}

func normStatus(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "unknown"
	}
	return s
}

// transcripts maps session id to file, leaving out the project folders of excluded directories,
// and, with Copies, the other files of its name.
func transcripts(c Config) (out map[string]string, copies map[string][]string) {
	var skip []string
	for _, d := range c.Exclude {
		if d = strings.TrimSpace(d); d != "" {
			skip = append(skip, projectSlug(filepath.Clean(d)))
		}
	}
	files, _ := filepath.Glob(filepath.Join(c.ClaudeDir, "projects", "*", "*.jsonl"))
	out, copies = make(map[string]string, len(files)), map[string][]string{}
	for _, f := range files {
		dir := filepath.Base(filepath.Dir(f))
		if slugUnder(dir, skip) {
			continue
		}
		id := strings.TrimSuffix(filepath.Base(f), ".jsonl")
		if had := out[id]; had != "" && c.Copies {
			if newer(had, f) {
				had, f = f, had
			}
			copies[id] = append(copies[id], had)
		}
		out[id] = f
	}
	return out, copies
}

// newer reports that file a was written to after b.
func newer(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err != nil || x.ModTime().After(y.ModTime())
}

// projectSlug is the folder name Claude Code gives a working directory.
func projectSlug(dir string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, dir)
}

func slugUnder(dir string, skip []string) bool {
	for _, s := range skip {
		if dir == s || strings.HasPrefix(dir, s+"-") {
			return true
		}
	}
	return false
}

// entrypointOf reads how a session was started from its first records, without reading the whole file.
func entrypointOf(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	read := 0
	for i := 0; i < 40 && read < 8<<20; i++ {
		line, err := r.ReadSlice('\n')
		read += len(line)
		if j := bytes.Index(line, []byte(`"entrypoint":"`)); j >= 0 {
			rest := line[j+len(`"entrypoint":"`):]
			if k := bytes.IndexByte(rest, '"'); k >= 0 {
				return string(rest[:k])
			}
		}
		if err == bufio.ErrBufferFull {
			for err == bufio.ErrBufferFull {
				line, err = r.ReadSlice('\n')
				read += len(line)
			}
		}
		if err != nil {
			return ""
		}
	}
	return ""
}

// programmatic is a session a program started through the SDK (KARMAX's own), not one he typed in.
func programmatic(entrypoint string) bool { return strings.HasPrefix(entrypoint, "sdk") }

func excluded(cwd string, dirs []string) bool {
	if cwd == "" {
		return false
	}
	for _, d := range dirs {
		d = strings.TrimRight(d, "/")
		if d != "" && (cwd == d || strings.HasPrefix(cwd, d+"/")) {
			return true
		}
	}
	return false
}

// repoOf names the repository a directory is in, by its top level.
func repoOf(dir string) string {
	for d, i := filepath.Clean(dir), 0; dir != "" && i < 12; d, i = filepath.Dir(d), i+1 {
		if info, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			if !info.IsDir() {
				return worktreeRepo(filepath.Join(d, ".git"), filepath.Base(d))
			}
			return filepath.Base(d)
		}
		if d == "/" || d == "." {
			break
		}
	}
	return ""
}

// worktreeRepo names the repository a worktree's .git file points into.
func worktreeRepo(gitFile, fallback string) string {
	b, err := os.ReadFile(gitFile)
	if err != nil {
		return fallback
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if i := strings.Index(dir, string(filepath.Separator)+".git"+string(filepath.Separator)); ok && i > 0 {
		return filepath.Base(strings.TrimSpace(dir[:i]))
	}
	return fallback
}

// deskNames maps a Claude Code session to what the desk calls it.
func deskNames(path string) map[string]string {
	out := map[string]string{}
	if path == "" {
		return out
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var st struct {
		Sessions []struct {
			Name   string `json:"name"`
			Label  string `json:"label"`
			Claude string `json:"claude_session"`
		} `json:"sessions"`
	}
	if json.Unmarshal(b, &st) != nil {
		return out
	}
	for _, s := range st.Sessions {
		name := s.Label
		if name == "" {
			name = s.Name
		}
		if s.Claude != "" && name != "" {
			out[s.Claude] = name
		}
	}
	return out
}

func recentAsks(t chatlog.Tail, n int) []string {
	var out []string
	for i := len(t.Said) - 1; i >= 0 && len(out) < n; i-- {
		if t.Said[i].Role == "user" {
			out = append(out, clip(t.Said[i].Text, 200))
		}
	}
	return out
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Transcript is the session's file, or "" when none was found.
func (s Session) Transcript() string { return s.transcript }

// Transcripts are all files of the session's name (Config.Copies), the newest
// first.
func (s Session) Transcripts() []string {
	if s.transcript == "" {
		return nil
	}
	return append([]string{s.transcript}, s.copies...)
}

// Ended is a session known only by its transcript file, as if it had ended.
func Ended(transcript string) Session {
	return Session{ID: strings.TrimSuffix(filepath.Base(transcript), ".jsonl"), Status: StatusEnded, transcript: transcript}
}
