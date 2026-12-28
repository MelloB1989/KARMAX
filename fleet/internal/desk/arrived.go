package desk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// sayProof is how long after its first Enter a message is looked for, at most,
// while neither the input box nor the transcript shows what became of it.
var sayProof = 10 * time.Second

// sayUnread is sayProof for a transcript that cannot be read: a call as another
// user may take 15 seconds to fail, and userRest passes before the next one.
const sayUnread = 50 * time.Second

// provedEvery is how often it is looked for.
const provedEvery = 200 * time.Millisecond

// PastedTag is what Claude Code puts around a long paste in its transcript.
var PastedTag = regexp.MustCompile(`</?pasted_content[^>]*>\n?`)

// anyTag is PastedTag, and one that a person wrote, as Claude Code writes that: <\pasted_content>.
var anyTag = regexp.MustCompile(`<[\\/]*pasted_content[^>]*>\n?`)

// Unpasted is text without such tags, to be compared with what Claude Code has of it.
func Unpasted(text string) string { return anyTag.ReplaceAllString(text, "") }

// What a line of a transcript says of Claude Code's own queue.
const (
	opQueued  = "enqueue"
	opNext    = "dequeue" // the oldest is read, as the next line says
	opRemoved = "remove"  // one is read between two steps, as the next line says, or is gone
	opTaken   = "popAll"
)

// Said are the texts that a line of a transcript has of what was sent to its
// Claude Code, waiting in Claude Code's own queue too, and when; none for any other line.
func Said(line []byte) (texts []string, at time.Time) {
	texts, at, op := said(line)
	if op != opQueued && op != "" {
		return nil, time.Time{}
	}
	return texts, at
}

// said is Said, and what the line did with Claude Code's own queue: opQueued
// put the texts there, and another line has them once they are read; opTaken
// took all that was there back into somebody's input box; opRemoved took the texts out.
func said(line []byte) (texts []string, at time.Time, op string) {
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
		return nil, time.Time{}, ""
	}
	op = l.Operation
	add := func(t string) {
		if t != "" {
			texts = append(texts, Unpasted(t))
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
	return texts, l.Timestamp, op
}

// taken says what became of text, on which Enter was pressed, the first time
// at since: false when it still stands in session name's input box, as paste
// if that is not "", true when it was sent. Only the transcript says that, or
// Claude Code where it shows the text in its own queue: what is not in the box
// any more may have been taken out, or be gone. Both are looked at for up to
// sayProof, and up to sayUnread while the transcript cannot be read. ErrUnsure when neither says it.
func (m *Manager) taken(ctx context.Context, name, text, paste string, since time.Time) (bool, error) {
	read := false // the transcript could be, once it should have had the text
	for {
		screen, err := m.screen(ctx, name)
		if err != nil {
			return false, notKnown(err)
		}
		box, _, err := m.inputBox(ctx, name)
		late := time.Since(since)
		is, looked := m.inTranscript(ctx, name, text, since)
		read = read || looked && late >= sayProof
		switch {
		case err != nil && !errors.Is(err, ErrNotTaking):
			return false, notKnown(err)
		case err == nil && wholeOf(box, text, paste) && !m.isBack(ctx, name, box):
			return false, nil
		case is, queued(screen, text):
			return true, nil
		case read, late >= sayUnread:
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

// arrived says that session name's transcript has text since then.
func (m *Manager) arrived(ctx context.Context, name, text string, since time.Time) bool {
	is, _ := m.inTranscript(ctx, name, text, since)
	return is
}

// A transcript is read from its end back to a line from before a time, in
// pieces, and no further than sinceMost; and in larger ones to where Claude
// Code's queue was empty.
const (
	sincePiece = 1 << 20
	emptyPiece = 8 << 20
	sinceMost  = 64 << 20
)

// Fate is what a transcript says became of a text since a time.
type Fate int

const (
	FateNone  Fate = iota // it does not have it, or the same words from before may be what it has
	FateWaits             // it waits in Claude Code's own queue
	FateTaken             // it waited there, and was taken out unread
	FateRead              // Claude Code has read it
)

// FateOf is the fate since then of the text that same knows, in the transcript
// that before reads as TranscriptBefore does. The same words from before that
// still waited in Claude Code's queue prove nothing when they are read, so it
// is read back to where that queue was empty. No transcript yet is FateNone; an
// error is one that cannot be read.
func FateOf(before func(to int64, limit int) ([]byte, int64, error), same func(text string) bool, since time.Time) (Fate, error) {
	since = since.Truncate(time.Millisecond) // a transcript's times have no more
	var b []byte
	for from, piece := int64(-1), sincePiece; ; {
		more, at, err := before(from, piece)
		if errors.Is(err, os.ErrNotExist) {
			return FateNone, nil
		}
		if err != nil {
			return FateNone, err
		}
		b, from = append(more, b...), at
		all := from <= 0 || len(b) >= sinceMost
		if !all && !beginsBefore(b, since) {
			continue
		}
		fate, sure, direct := fateIn(b, same, since)
		switch {
		case fate != FateRead || sure || from <= 0:
			return fate, nil
		case all && direct:
			return fate, nil
		case all:
			return FateNone, nil
		}
		piece = emptyPiece
	}
}

// fateIn is FateOf in lines alone. A FateRead is sure when that queue was
// emptied before it, and direct when nothing came out of the queue since.
func fateIn(b []byte, same func(text string) bool, since time.Time) (fate Fate, sure, direct bool) {
	before := 0 // how many from before wait
	direct = true
	for line := range bytes.Lines(b) {
		texts, at, op := said(line)
		old := at.Before(since)
		switch op {
		case opTaken:
			before, sure = 0, true
			if fate == FateWaits {
				fate = FateTaken
			}
			continue
		case opNext:
			direct = direct && old
			continue
		}
		if !slices.ContainsFunc(texts, same) {
			direct = direct && (old || op != opRemoved)
			continue
		}
		switch {
		case op == opRemoved:
			direct = direct && old
			if fate == FateWaits && before == 0 {
				fate = FateTaken // until the line that has it read
			}
		case op == opQueued && old:
			before++
		case op == opQueued:
			fate = FateWaits
		case before > 0:
			before--
		case !old:
			return FateRead, sure, direct
		}
	}
	return fate, sure, direct
}

// inTranscript says that session name's transcript has text since then, and
// whether it could be read.
func (m *Manager) inTranscript(ctx context.Context, name, text string, since time.Time) (is, read bool) {
	m.mu.Lock()
	var r record
	if i := m.find(name); i >= 0 {
		r = m.st.Sessions[i]
	}
	m.mu.Unlock()
	if r.Claude == "" {
		return false, true
	}
	want := loose(Unpasted(text))
	fate, err := FateOf(func(to int64, limit int) ([]byte, int64, error) {
		return m.TranscriptBefore(ctx, r.User, r.Claude, to, limit)
	}, func(t string) bool { return loose(norm.NFC.String(t)) == want }, since)
	return fate == FateWaits || fate == FateRead, err == nil
}

// Queues says that session name's screen shows messages in Claude Code's own
// queue: while it compacts, its transcript does not have them yet.
func (m *Manager) Queues(ctx context.Context, name string) (bool, error) {
	screen, err := m.screen(ctx, name)
	return err == nil && slices.ContainsFunc(strings.Split(screen, "\n"), queuedNote.MatchString), err
}

// beginsBefore says that b, the end of a transcript, has a line from before since.
func beginsBefore(b []byte, since time.Time) bool {
	for line := range bytes.Lines(b) {
		var l struct {
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &l) == nil && !l.Timestamp.IsZero() { // the first one may be cut
			return l.Timestamp.Before(since)
		}
	}
	return false
}
