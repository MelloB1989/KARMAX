package chatmemory

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Turn is one thing a person typed or an assistant wrote in a Claude Code
// session: prose only. Tool calls, tool output and the output of commands run
// in the session are never turns, for that is where secrets and logs live.
type Turn struct {
	// Session is the session the record names. A resumed session's file can
	// carry the turns of the session it resumed under that session's id.
	Session string
	ID      string // the record's uuid
	Role    string // "user" or "assistant"
	Text    string
	At      time.Time
	Cwd     string

	off int64 // where its line starts in the file
	// key is the same for one thing said, in whatever file and under whatever
	// ids: a forked or copied session gives its turns new ones.
	key string
}

// turnKey is of who said a text and when.
func turnKey(t Turn) string {
	h := sha256.Sum256([]byte(t.Role + "\n" + t.At.UTC().Format(time.RFC3339Nano) + "\n" + t.Text))
	return hex.EncodeToString(h[:keySize/2])
}

const keySize = 16

// Transcript is one session file, read.
type Transcript struct {
	// ID is the file's own session id.
	ID string
	// First is the session its first turn was written in: another one's when
	// this session resumed that one.
	First string
	Turns []Turn
	// Cut: the file ends inside a line, which was not read. The next read,
	// once the line is whole, takes it up.
	Cut        bool
	Entrypoint string
}

// transcriptRecord is the part of a transcript line capture reads.
type transcriptRecord struct {
	Type             string `json:"type"`
	UUID             string `json:"uuid"`
	SessionID        string `json:"sessionId"`
	Timestamp        string `json:"timestamp"`
	Cwd              string `json:"cwd"`
	Entrypoint       string `json:"entrypoint"`
	IsSidechain      bool   `json:"isSidechain"`
	IsMeta           bool   `json:"isMeta"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	ToolUseResult    any    `json:"toolUseResult"`
	// Origin says who a user record is from; the harness writes them too.
	Origin struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	// Attachment holds what the person typed while the assistant was working.
	Attachment struct {
		Type        string          `json:"type"`
		CommandMode string          `json:"commandMode"`
		Prompt      json.RawMessage `json:"prompt"`
		Origin      struct {
			Kind string `json:"kind"`
		} `json:"origin"`
	} `json:"attachment"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// maxLine bounds one transcript line; a longer one is skipped whole.
const maxLine = 8 << 20

// ReadTranscript reads a session file's prose, in order.
func ReadTranscript(path string) (Transcript, error) {
	r := reading{tr: Transcript{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}}
	err := r.more(path)
	return r.tr, err
}

// reading is how far a transcript was read. Claude Code only adds to the end
// of one, so a file that grew is read on from there. tr.Turns loses those that
// were used.
type reading struct {
	tr   Transcript
	info os.FileInfo // the file when this process read it; nil: it did not
	size int64       // the file's then
	off  int64       // after the last whole line
	mark string      // markOf the file at off
	cwd  string
	// copied: a turn before here was read already. lost are the offsets of
	// turns that were passed unread since.
	copied bool
	lost   []int64
	kept   place // as last stored
}

// place is how far a transcript is done with, for the next start of KARMAX:
// every turn before Off is in memory, dropped, or older than capture looks.
type place struct {
	Path string `json:"path"`
	Chat string `json:"chat"`
	Off  int64  `json:"off"`
	// Size and Mark tell that it is still the same file: shorter, or with
	// other words at its start or before Off, it is read from the start.
	Size int64  `json:"size"`
	Mark string `json:"mark"`
	// After is the cursor all before Off had passed.
	After Cursor `json:"after"`
	// What was read before Off and still counts after it.
	First      string `json:"first,omitempty"`
	Entrypoint string `json:"entrypoint,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Copied     bool   `json:"copied,omitempty"`
}

const markSize = 4 << 10

// markOf is a hash of the first bytes of a file and of those before off.
func markOf(f io.ReaderAt, off int64) (string, error) {
	h := sha256.New()
	for _, from := range []int64{0, max(0, off-markSize)} {
		if _, err := io.Copy(h, io.NewSectionReader(f, from, min(off, markSize))); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// goOn is the reading of a file that was read up to p before a restart.
func (r *reading) goOn(p place) {
	r.off, r.size, r.mark, r.cwd, r.kept = p.Off, p.Size, p.Mark, p.Cwd, p
	r.tr.First, r.tr.Entrypoint, r.copied = p.First, p.Entrypoint, p.Copied
}

// place is how far the file is done with once passed drops its turns, false when
// there is nothing to store: it is stored already, or the file is not the one
// that was read.
func (r *reading) place(path, chat string, after Cursor, passed, heard func(Turn) bool) (place, bool) {
	r.pass(passed, heard)
	p := place{Path: path, Chat: chat, Off: r.off, Size: r.size, Mark: r.mark, After: after,
		First: r.tr.First, Entrypoint: r.tr.Entrypoint, Cwd: r.cwd, Copied: r.copied}
	if len(r.tr.Turns) > 0 {
		// Cwd is the turn's own, which is that of the lines before it or newer.
		p.Off, p.Cwd = r.tr.Turns[0].off, r.tr.Turns[0].Cwd
	}
	if p.Off == 0 || p.Off == r.kept.Off && p.Size == r.kept.Size && p.Chat == r.kept.Chat && (p.Off != r.off || p.Mark == r.kept.Mark) {
		return p, false
	}
	if p.Off != r.off {
		f, err := os.Open(path)
		if err != nil {
			return p, false
		}
		defer f.Close()
		if now, err := markOf(f, r.off); err != nil || now != r.mark {
			return p, false
		}
		if p.Mark, err = markOf(f, p.Off); err != nil {
			return p, false
		}
	}
	return p, true
}

// pass drops the turns there is nothing more to do with.
//
// One that is passed and was never read, after some that were, was a fork's own
// and is too old: it is counted in lost.
func (r *reading) pass(passed, heard func(Turn) bool) {
	r.tr.Turns = slices.DeleteFunc(r.tr.Turns, func(t Turn) bool {
		gone := passed(t)
		switch {
		case heard == nil:
		case heard(t):
			r.copied = true
		case gone && r.copied:
			r.lost = append(r.lost, t.off)
		}
		return gone
	})
}

// asIs reports a file nobody wrote to since it was read.
func (r *reading) asIs(info os.FileInfo) bool {
	return r.info != nil && os.SameFile(r.info, info) && r.info.Size() == info.Size() && r.info.ModTime().Equal(info.ModTime())
}

// next is the reading to go on with: this one if the file only grew, else a
// new one from its start.
func (r *reading) next(f *os.File, info os.FileInfo) *reading {
	if r.off > 0 && info.Size() >= r.size {
		if now, err := markOf(f, r.off); err == nil && now == r.mark {
			return r
		}
	}
	return &reading{tr: Transcript{ID: r.tr.ID}}
}

// more reads what the file holds past the offset.
func (r *reading) more(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	n := r.next(f, info)
	if _, err := f.Seek(n.off, io.SeekStart); err != nil {
		return err
	}
	b := bufio.NewReaderSize(f, 64<<10)
	for {
		line, size, err := readLine(b)
		if errors.Is(err, io.EOF) {
			n.tr.Cut = len(strings.TrimSpace(string(line))) > 0
			n.info, n.size = info, info.Size()
			if n.mark, err = markOf(f, n.off); err != nil {
				return err
			}
			*r = *n
			return nil
		}
		if err != nil {
			return err
		}
		at := n.off
		n.off += size
		var rec transcriptRecord
		if len(line) > maxLine || json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.Cwd != "" {
			n.cwd = rec.Cwd
		}
		if n.tr.Entrypoint == "" && rec.Entrypoint != "" {
			n.tr.Entrypoint = rec.Entrypoint
		}
		if t, ok := turnOf(rec, n.tr.ID, n.cwd); ok {
			t.off = at
			n.tr.Turns = append(n.tr.Turns, t)
			if n.tr.First == "" {
				n.tr.First = t.Session
			}
		}
	}
}

// readLine is one whole line without its newline and its size with it; io.EOF
// with what was left when the file ends without one.
func readLine(r *bufio.Reader) (out []byte, size int64, err error) {
	for {
		chunk, err := r.ReadSlice('\n')
		size += int64(len(chunk))
		if len(out) <= maxLine {
			out = append(out, chunk...)
		}
		switch {
		case err == nil:
			return out[:len(out)-1], size, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return out, size, err
		}
	}
}

func turnOf(rec transcriptRecord, file, cwd string) (Turn, bool) {
	if a := rec.Attachment; rec.Type == "attachment" && a.Type == "queued_command" && a.CommandMode != "task-notification" {
		rec.Type, rec.Origin.Kind, rec.Message.Content = "user", a.Origin.Kind, a.Prompt
	}
	if k := rec.Origin.Kind; rec.Type == "user" && k != "" && k != "human" {
		return Turn{}, false
	}
	if (rec.Type != "user" && rec.Type != "assistant") || rec.IsMeta || rec.IsSidechain || rec.IsCompactSummary ||
		rec.ToolUseResult != nil {
		return Turn{}, false
	}
	text := strings.TrimSpace(withoutCommandOutput(proseOf(rec.Message.Content)))
	if text == "" || strings.HasPrefix(text, "[Request interrupted by user") {
		return Turn{}, false
	}
	at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
	session := rec.SessionID
	if session == "" {
		session = file
	}
	t := Turn{Session: session, ID: rec.UUID, Role: rec.Type, Text: text, At: at, Cwd: cwd}
	t.key = turnKey(t)
	return t, true
}

// proseOf is a message's text parts. A string body is a person typing; a list
// of parts carries tool calls and tool results, which are not prose.
func proseOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b []string
	for _, p := range parts {
		if p.Type == "text" {
			b = append(b, p.Text)
		}
	}
	return strings.Join(b, "\n")
}

// commandTags wrap what Claude Code records of commands run in a session and
// of what the harness added: none of it is something a person said.
var commandTags = []string{"bash-input", "bash-stdout", "bash-stderr", "local-command-stdout", "local-command-stderr",
	"local-command-caveat", "command-name", "command-message", "command-args", "command-stdout", "system-reminder",
	"task-notification", "cross-session-message", "user-prompt-submit-hook", "pasted_content"}

// withoutCommandOutput removes every tagged block of commandTags.
func withoutCommandOutput(s string) string {
	for _, tag := range commandTags {
		open, end := "<"+tag, "</"+tag // the closing tag may carry an id too
		for {
			i := strings.Index(s, open)
			if i < 0 {
				break
			}
			j := strings.Index(s[i:], end)
			if j < 0 {
				s = s[:i]
				break
			}
			k := strings.IndexByte(s[i+j:], '>')
			if k < 0 {
				s = s[:i]
				break
			}
			s = s[:i] + s[i+j+k+1:]
		}
	}
	return s
}
