package desk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Messages that did arrive, by transcripts as Claude Code 2.1.356 writes them.
func TestReviewWhatArrivedIsSent(t *testing.T) {
	t.Parallel()
	d, _, _ := leftDesk(t)
	since := time.Now()
	line := func(kind, text string, at time.Duration) string {
		l := map[string]any{"type": "user", "timestamp": since.Add(at).UTC().Format("2006-01-02T15:04:05.000Z"), "message": map[string]any{"role": "user", "content": text}}
		if op, ok := strings.CutPrefix(kind, "queue "); ok {
			l["type"], l["operation"], l["content"] = "queue-operation", op, text
			delete(l, "message")
		}
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	const old, now = -time.Minute, time.Second
	for name, x := range map[string]struct{ sent, lines string }{
		// It writes what its input box held in the composed form (NFC).
		"a decomposed letter, as a Mac names files": {"cafe\u0301 is open", line("user", "caf\u00e9 is open", now)},
		"a decomposed Hangul syllable":              {"\u1112\u1161\u11ab", line("user", "\ud55c", now)},
		"a Hindi letter that has no composed form":  {"\u0958\u0932\u092e", line("user", "\u0915\u093c\u0932\u092e", now)},
		// Up at the terminal takes what waits back into the box: popAll. Then the same words are sent again.
		"the same words were taken back before": {"yes", line("queue enqueue", "yes", old) + line("queue popAll", "yes", old) + line("user", "yes", now)},
		"words about Claude Code's own tag":     {"what is <pasted_content> for", line("user", "what is <pasted_content> for", now)},
		// A picture that a tool read right after it.
		"a megabyte after it": {"look at it", line("user", "look at it", now) + line("user", strings.Repeat("x", 1<<20), now)},
	} {
		f := filepath.Join(d.ClaudeDir, "projects", "x", d.list(0)[0].Claude+".jsonl")
		if err := os.WriteFile(f, []byte(x.lines), 0o600); err != nil {
			t.Fatal(err)
		}
		if !d.arrived(context.Background(), "chat-1", plainMessage(x.sent), since) {
			t.Errorf("%s: it is in the transcript, and is not found there", name)
		}
	}
}
