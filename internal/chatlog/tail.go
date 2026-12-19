package chatlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"
)

// Said is one thing a person typed or an assistant wrote, without tools.
type Said struct {
	Role string    `json:"role"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// Tail is the end of a session file: what was said lately, and where.
type Tail struct {
	Said   []Said
	Title  string
	Cwd    string
	Branch string
	Last   time.Time
	// Entrypoint is how the session was started: "cli" for a person, "sdk-…" for a program.
	Entrypoint string
}

// tailRecord is the subset of a line the tail reads.
type tailRecord struct {
	Type        string `json:"type"`
	AITitle     string `json:"aiTitle"`
	Timestamp   string `json:"timestamp"`
	Cwd         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	Entrypoint  string `json:"entrypoint"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	Message     struct {
		Content content `json:"content"`
	} `json:"message"`
}

// ReadTail reads the last maxBytes of a session file: prose only, since tool output is where secrets live.
func ReadTail(path string, maxBytes int64) (Tail, error) {
	var t Tail
	f, err := os.Open(path)
	if err != nil {
		return t, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return t, err
	}
	start := info.Size() - maxBytes
	if start < 0 || maxBytes <= 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return t, err
	}
	r := bufio.NewReaderSize(f, 64*1024)
	if start > 0 {
		// Mid-line: the first line is a fragment of one already cut off.
		if _, err := r.ReadBytes('\n'); err != nil {
			return t, nil
		}
	}
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			t.add(line)
		}
		if err != nil {
			break
		}
	}
	return t, nil
}

func (t *Tail) add(line []byte) {
	var rec tailRecord
	if json.Unmarshal(line, &rec) != nil {
		return // a half-written last line, or a shape this build does not know
	}
	if rec.Type == "ai-title" && rec.AITitle != "" {
		t.Title = rec.AITitle
	}
	if rec.Cwd != "" {
		t.Cwd = rec.Cwd
	}
	if rec.GitBranch != "" {
		t.Branch = rec.GitBranch
	}
	if rec.Entrypoint != "" {
		t.Entrypoint = rec.Entrypoint
	}
	at := parseTime(rec.Timestamp)
	if at.After(t.Last) {
		t.Last = at
	}
	if (rec.Type != "user" && rec.Type != "assistant") || rec.IsSidechain || rec.IsMeta {
		return
	}
	var text string
	for _, p := range rec.Message.Content {
		if p.Type == "text" {
			text = joinProse(text, p.Text)
		}
	}
	text = strings.TrimSpace(text)
	if text == "" || (rec.Type == "user" && injected(text)) {
		return
	}
	if n := len(t.Said); n > 0 && rec.Type == "assistant" && t.Said[n-1].Role == "assistant" {
		t.Said[n-1].Text = joinProse(t.Said[n-1].Text, text)
		return
	}
	t.Said = append(t.Said, Said{Role: rec.Type, Text: text, At: at})
}

// injected is text the CLI put in the user's turn, not something they typed.
func injected(s string) bool {
	return strings.HasPrefix(s, "<") || strings.HasPrefix(s, "[Request interrupted") ||
		strings.HasPrefix(s, "Caveat: ")
}
