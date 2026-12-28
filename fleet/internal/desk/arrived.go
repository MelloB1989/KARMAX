package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// sayProof is how long after its first Enter a message is looked for, at most,
// while no input box shows whether it was taken: a dialog may be over it.
var sayProof = 10 * time.Second

// PastedTag is what Claude Code puts around a long paste in its transcript.
var PastedTag = regexp.MustCompile(`</?pasted_content[^>]*>\n?`)

// Said are the texts that a line of a transcript has of what was sent to its
// Claude Code, waiting in Claude Code's own queue too, and when; none for any other line.
func Said(line []byte) (texts []string, at time.Time) {
	var l struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Content   string    `json:"content"` // of a queue-operation
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Prompt json.RawMessage `json:"prompt"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &l) != nil || l.Type == fleetapi.TurnAssistant || l.Timestamp.IsZero() { // what has no time is Claude Code's own copy
		return nil, time.Time{}
	}
	add := func(t string) {
		if t != "" {
			texts = append(texts, PastedTag.ReplaceAllString(t, ""))
		}
	}
	add(l.Content)
	for _, raw := range []json.RawMessage{l.Message.Content, l.Attachment.Prompt} {
		var one string
		var blocks []struct{ Text string }
		if json.Unmarshal(raw, &one) == nil {
			add(one)
		} else if json.Unmarshal(raw, &blocks) == nil {
			for _, b := range blocks {
				add(b.Text)
			}
		}
	}
	return texts, l.Timestamp
}

// taken says what became of text, on which Enter was pressed, the first time
// at since: false when it still stands in session name's input box, true when
// it was sent. A screen without an input box proves nothing: it is looked at
// again, and the transcript is, for up to sayProof. ErrUnsure when neither says it.
func (m *Manager) taken(ctx context.Context, name, text string, since time.Time) (bool, error) {
	for {
		box, _, err := m.inputBox(ctx, name)
		switch {
		case err == nil:
			return !holdsText(box, text) || m.isBack(ctx, name, box), nil
		case !errors.Is(err, ErrNotTaking):
			return false, notKnown(err)
		case m.arrived(ctx, name, text, since):
			return true, nil
		case time.Since(since) >= sayProof:
			return false, notKnown(fmt.Errorf("no input box shows, and its transcript does not have it: %w", err))
		}
		if err := pause(ctx, askEvery); err != nil {
			return false, notKnown(err)
		}
	}
}

// arrived says that session name's transcript has text since then. The same
// words from shortly before prove nothing: those may be read only now.
func (m *Manager) arrived(ctx context.Context, name, text string, since time.Time) bool {
	m.mu.Lock()
	var r record
	if i := m.find(name); i >= 0 {
		r = m.st.Sessions[i]
	}
	m.mu.Unlock()
	if r.Claude == "" {
		return false
	}
	b, _, err := m.TranscriptBefore(ctx, r.User, r.Claude, -1, 1<<20)
	if err != nil {
		return false // there is none yet, or it cannot be read
	}
	is, want := false, loose(text)
	for line := range bytes.Lines(b) {
		texts, at := Said(line)
		if !slices.ContainsFunc(texts, func(t string) bool { return loose(t) == want }) {
			continue
		}
		if at.Before(since.Truncate(time.Millisecond)) { // a transcript's times have no more
			return false
		}
		is = true
	}
	return is
}
