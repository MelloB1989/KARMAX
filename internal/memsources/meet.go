package memsources

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
)

// Meet reads the notes the assistant writes after each Google Meet meeting
// (<Dir>/<meeting id>/summary.md, beside meta.json and the transcript). A
// meeting is new to memory when its notes are written; a meeting whose notes
// are rewritten is read again.
type Meet struct {
	// Dir holds one directory per meeting (~/.karmax/meetings).
	Dir      string
	Location *time.Location
	// MaxNotes bounds one meeting's notes (6000 characters).
	MaxNotes int
}

type meeting struct {
	id      string
	notes   string
	written time.Time
	meta    struct {
		Title     string   `json:"title"`
		Code      string   `json:"code"`
		Organizer string   `json:"organizer"`
		Attendees []string `json:"attendees"`
		CreatedAt string   `json:"created_at"`
		EndedAt   string   `json:"ended_at"`
	}
}

func (m *Meet) meetings() ([]meeting, error) {
	entries, err := os.ReadDir(m.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []meeting
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(m.Dir, e.Name())
		st, err := os.Stat(filepath.Join(dir, "summary.md"))
		if err != nil {
			continue
		}
		mt := meeting{id: e.Name(), written: st.ModTime()}
		if b, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil {
			_ = json.Unmarshal(b, &mt.meta)
		}
		out = append(out, mt)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].written.Equal(out[j].written) {
			return out[i].written.Before(out[j].written)
		}
		return out[i].id < out[j].id
	})
	return out, nil
}

// Chats is the one meetings directory, active when notes were last written.
func (m *Meet) Chats(context.Context) ([]chatmemory.Chat, error) {
	ms, err := m.meetings()
	if err != nil {
		return nil, err
	}
	c := chatmemory.Chat{ID: "meetings", Name: "Google Meet meetings", Kind: "meeting notes", IsGroup: true}
	if n := len(ms); n > 0 {
		c.LastMessageAt = ms[n-1].written
	}
	return []chatmemory.Chat{c}, nil
}

// Messages are the meetings whose notes were written after the cursor.
func (m *Meet) Messages(_ context.Context, chat chatmemory.Chat, after chatmemory.Cursor, limit int) ([]chatmemory.Message, error) {
	ms, err := m.meetings()
	if err != nil {
		return nil, err
	}
	maxNotes := m.MaxNotes
	if maxNotes <= 0 {
		maxNotes = 6000
	}
	var out []chatmemory.Message
	for _, mt := range ms {
		msg := chatmemory.Message{ID: mt.id, Chat: chat.ID, At: mt.written, Sender: "meeting-notes",
			SenderName: "the assistant's meeting notes"}
		if after.Passed(msg) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.Dir, mt.id, "summary.md"))
		if err != nil {
			continue
		}
		notes := strings.TrimSpace(string(b))
		if len(notes) > maxNotes {
			notes = notes[:maxNotes] + "…"
		}
		started, _ := time.Parse(time.RFC3339Nano, mt.meta.CreatedAt)
		if started.IsZero() {
			started = mt.written
		}
		title := mt.meta.Title
		if title == "" {
			title = "untitled meeting"
		}
		head := fmt.Sprintf("[meeting] %q on %s (id %s", title, local(started, m.Location), mt.id)
		if mt.meta.Code != "" {
			head += ", meet.google.com/" + mt.meta.Code
		}
		head += ")"
		if mt.meta.Organizer != "" {
			head += "; organiser " + mt.meta.Organizer
		}
		if len(mt.meta.Attendees) > 0 {
			head += "; invited " + strings.Join(mt.meta.Attendees, ", ")
		}
		// Kept as lines: the syncer folds whitespace, so the sections are
		// marked where the newlines were.
		msg.Content = head + ". NOTES: " + strings.ReplaceAll(notes, "\n", " ⏎ ")
		out = append(out, msg)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// Name: the notes are the assistant's own.
func (m *Meet) Name(context.Context, string) string { return "" }
