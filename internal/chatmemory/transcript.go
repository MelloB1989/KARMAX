package chatmemory

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
}

// Transcript is one session file, read.
type Transcript struct {
	// ID is the file's own session id.
	ID    string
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
	tr := Transcript{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	f, err := os.Open(path)
	if err != nil {
		return tr, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	cwd := ""
	for {
		line, err := readLine(r)
		if errors.Is(err, io.EOF) {
			tr.Cut = len(strings.TrimSpace(string(line))) > 0
			return tr, nil
		}
		if err != nil {
			return tr, err
		}
		var rec transcriptRecord
		if len(line) > maxLine || json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.Cwd != "" {
			cwd = rec.Cwd
		}
		if tr.Entrypoint == "" && rec.Entrypoint != "" {
			tr.Entrypoint = rec.Entrypoint
		}
		if t, ok := turnOf(rec, tr.ID, cwd); ok {
			tr.Turns = append(tr.Turns, t)
		}
	}
}

// readLine is one whole line without its newline; io.EOF with what was left
// when the file ends without one.
func readLine(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(out) <= maxLine {
			out = append(out, chunk...)
		}
		switch {
		case err == nil:
			return out[:len(out)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return out, err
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
	return Turn{Session: session, ID: rec.UUID, Role: rec.Type, Text: text, At: at, Cwd: cwd}, true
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
