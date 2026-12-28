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

// The same words waited in Claude Code's queue from long before, with more than
// a piece of the transcript after them: when they are read, that is not the new message.
func TestReviewOldWordsFarBackAreNotTheNewOnes(t *testing.T) {
	t.Parallel()
	d, _, _ := leftDesk(t)
	since := time.Now()
	line := func(l map[string]any, at time.Duration) string {
		l["timestamp"] = since.Add(at).UTC().Format("2006-01-02T15:04:05.000Z")
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	said := func(text string) map[string]any {
		return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
	}
	for name, between := range map[string]int{"near": 10, "far": 1 << 20} {
		lines := line(map[string]any{"type": "queue-operation", "operation": "enqueue", "content": "yes"}, -time.Minute) +
			line(said(strings.Repeat("x", between)), -30*time.Second) +
			line(said("short"), -20*time.Second) +
			line(map[string]any{"type": "queue-operation", "operation": "dequeue"}, time.Second) + // as Claude Code writes before each that it reads
			line(said("yes"), time.Second)
		f := filepath.Join(d.ClaudeDir, "projects", "x", d.list(0)[0].Claude+".jsonl")
		if err := os.WriteFile(f, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		if d.arrived(context.Background(), "chat-1", "yes", since) {
			t.Errorf("%s: the old words were read, and the new message is told as sent", name)
		}
	}
}
