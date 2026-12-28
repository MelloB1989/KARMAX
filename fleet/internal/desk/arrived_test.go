package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A dialog is over the input box right after the Enter: the transcript says whether the message went in.
func TestADialogRightAfterTheEnter(t *testing.T) {
	t.Parallel()
	const text = "hello there"
	line := func(kind, text string, ago time.Duration) string {
		stamp := fmt.Sprintf(`"timestamp":%q,`, time.Now().Add(-ago).UTC().Format("2006-01-02T15:04:05.000Z"))
		switch kind {
		case "queue":
			return `{"type":"queue-operation","operation":"enqueue",` + stamp + `"content":"` + text + `"}` + "\n"
		case "copy":
			return `{"type":"api-request-blob","content":"` + text + `"}` + "\n"
		case "answer":
			return `{"type":"assistant",` + stamp + `"message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
		case "paste":
			text = `\n\n<pasted_content id=\"fbb3\">\n` + text + `\n</pasted_content>`
		}
		return `{"type":"user",` + stamp + `"message":{"role":"user","content":"` + text + `"}}` + "\n"
	}
	for name, x := range map[string]struct {
		lines func() string
		sent  bool
	}{
		"it is in":                            {func() string { return line("copy", text, 0) + line("user", text, 0) }, true},
		"as a paste":                          {func() string { return line("paste", text, 0) }, true},
		"in Claude Code's own queue":          {func() string { return line("queue", text, 0) }, true},
		"no transcript":                       {nil, false},
		"another's is in":                     {func() string { return line("user", text+" too", 0) }, false},
		"only Claude's own words":             {func() string { return line("answer", text, 0) }, false},
		"the same words from before are read": {func() string { return line("queue", text, time.Minute) + line("user", text, 0) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d, got, _ := leftDesk(t)
			for _, f := range []string{".misses", ".asks"} {
				if err := os.WriteFile(got+f, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(d.ClaudeDir, "projects", "x")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			go func() {
				for { // the Enter was taken
					if _, err := os.Stat(got + ".misses"); err != nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(time.Second)
				if x.lines != nil {
					_ = os.WriteFile(filepath.Join(dir, d.list(0)[0].Claude+".jsonl"), []byte(x.lines()), 0o600)
				}
			}()
			start := time.Now()
			err := d.Say(ctx, "chat-1", text, nil)
			took := time.Since(start)
			mark, _ := d.marks(ctx, "chat-1")
			if x.sent && (err != nil || mark != "") {
				t.Errorf("%v, marked %q", err, mark)
			}
			if !x.sent && (!errors.Is(err, ErrUnsure) || mark != markOf(plainMessage(text)) || took > sayProof+3*time.Second) {
				t.Errorf("after %s: %v, marked %q", took, err, mark)
			}
			if x.sent {
				return
			}
			// The dialog goes, and the text stands there still: Enter sends it, once.
			if err := os.Remove(got + ".asks"); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				if typed, err := d.Typed(ctx, "chat-1", text); err == nil && typed == TypedStands {
					break
				}
			}
			if err := d.Enter(ctx, "chat-1", text, nil); err != nil {
				t.Error(err)
			}
			if in := typed(got); strings.Count(in, text) != 1 {
				t.Errorf("in: %q", in)
			}
		})
	}
}
