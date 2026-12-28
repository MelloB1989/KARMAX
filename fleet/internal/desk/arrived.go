package desk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// sayProof is how long after its first Enter a message is looked for, at most,
// while neither the input box nor the transcript shows what became of it.
var sayProof = 10 * time.Second

// provedEvery is how often it is looked for.
const provedEvery = 200 * time.Millisecond

// PastedTag is what Claude Code puts around a long paste in its transcript.
var PastedTag = regexp.MustCompile(`</?pasted_content[^>]*>\n?`)

// Said are the texts that a line of a transcript has of what was sent to its
// Claude Code, waiting in Claude Code's own queue too, and when; none for any other line.
func Said(line []byte) (texts []string, at time.Time) {
	texts, at, _ = said(line)
	return texts, at
}

// said is Said, and whether the line only puts them into Claude Code's own
// queue: another has them once they are read there.
func said(line []byte) (texts []string, at time.Time, waits bool) {
	var l struct {
		Operation string    `json:"operation"` // of a queue-operation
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
		return nil, time.Time{}, false
	}
	if waits = l.Operation == "enqueue"; !waits && l.Operation != "" {
		return nil, time.Time{}, false // out of that queue: to be read, or back into somebody's input box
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
	return texts, l.Timestamp, waits
}

// taken says what became of text, on which Enter was pressed, the first time
// at since: false when it still stands in session name's input box, as paste
// if that is not "", true when it was sent. Only the transcript says that, or
// Claude Code where it shows the text in its own queue: what is not in the box
// any more may have been taken out, or be gone. Both are looked at for up to
// sayProof. ErrUnsure when neither says it.
func (m *Manager) taken(ctx context.Context, name, text, paste string, since time.Time) (bool, error) {
	for {
		screen, err := m.screen(ctx, name)
		if err != nil {
			return false, notKnown(err)
		}
		box, _, err := m.inputBox(ctx, name)
		switch {
		case err != nil && !errors.Is(err, ErrNotTaking):
			return false, notKnown(err)
		case err == nil && wholeOf(box, text, paste) && !m.isBack(ctx, name, box):
			return false, nil
		case m.arrived(ctx, name, text, since), queued(screen, text):
			return true, nil
		case time.Since(since) >= sayProof:
			return false, notKnown(cmp.Or(err, errors.New("its transcript does not have it")))
		}
		if err := pause(ctx, provedEvery); err != nil {
			return false, notKnown(err)
		}
	}
}

// queuedNote is under the messages that a Claude Code at work has in its queue,
// and cutLines at the end of a long one there.
var (
	queuedNote = regexp.MustCompile(`^\s*⎿\s+Queued\b`)
	cutLines   = regexp.MustCompile(`^\s*… \+\d+ lines?$`)
)

// queued says that screen shows text as the last message in Claude Code's own
// queue. While it compacts, its transcript does not say so before it is done.
func queued(screen, text string) bool {
	lines := strings.Split(screen, "\n")
	end := len(lines) - 1
	for ; end >= 0 && !queuedNote.MatchString(lines[end]); end-- {
	}
	begin := end - 1
	for ; begin >= 0 && !strings.HasPrefix(lines[begin], "❯"); begin-- {
	}
	if begin < 0 {
		return false
	}
	last, want := lines[begin:end], loose(text)
	cut := cutLines.MatchString(strings.TrimRight(last[len(last)-1], " "))
	if cut {
		last = last[:len(last)-1]
	}
	is := loose(strings.TrimPrefix(strings.Join(last, "\n"), "❯"))
	return is == want || cut && utf8.RuneCountInString(is) >= leastTail && strings.HasPrefix(want, is)
}

// arrived says that session name's transcript has text since then. The same
// words from before that still wait in Claude Code's queue prove nothing when
// they are read.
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
	before, want := 0, loose(text) // how many from before wait
	for line := range bytes.Lines(b) {
		texts, at, waits := said(line)
		if !slices.ContainsFunc(texts, func(t string) bool { return loose(t) == want }) {
			continue
		}
		old := at.Before(since.Truncate(time.Millisecond)) // a transcript's times have no more
		switch {
		case waits && old:
			before++
		case before > 0 && !waits:
			before--
		case !old:
			return true
		}
	}
	return false
}
