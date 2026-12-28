package desk

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Messages that did arrive, and what the transcript of their Claude Code says of them.
func TestReviewFateOfWhatArrived(t *testing.T) {
	t.Parallel()
	since := time.Now()
	line := func(op, text string, at time.Duration) string {
		when := since.Add(at).UTC().Format("2006-01-02T15:04:05.000Z")
		if op == "user" {
			return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", when, text)
		}
		return fmt.Sprintf(`{"type":"queue-operation","operation":%q,"timestamp":%q,"content":%q}`+"\n", op, when, text)
	}
	const old, now = -time.Minute, time.Second
	long := strings.Repeat(line("user", strings.Repeat("x", 1<<20), -time.Hour), 66)
	for name, b := range map[string]string{
		"it waited and was read":                                  line("enqueue", "yes", now) + line("dequeue", "", now) + line("user", "yes", now),
		"it waited and was read, in a transcript of 66 MiB":       long + line("enqueue", "yes", now) + line("dequeue", "", now) + line("user", "yes", now),
		"another waited and was read before it, in one of 66 MiB": long + line("enqueue", "other", old) + line("dequeue", "", now) + line("user", "other", now) + line("user", "yes", now),
		"the same words waited when Claude Code was started anew": line("enqueue", "yes", old) + line("user", "yes", now),
		"the same words were removed unread, and it came at once": line("enqueue", "yes", old) + line("remove", "yes", old) + line("user", "yes", now),
	} {
		fate, err := FateOf(func(to int64, limit int) ([]byte, int64, error) {
			if to < 0 {
				to = int64(len(b))
			}
			from := max(0, to-int64(limit))
			return []byte(b[from:to]), from, nil
		}, func(s string) bool { return s == "yes" }, since)
		if err != nil || fate != FateRead && fate != FateWaits {
			t.Errorf("%s: fate %v %v", name, fate, err)
		}
	}
}
