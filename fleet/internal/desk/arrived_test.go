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
		case "next":
			return `{"type":"queue-operation","operation":"dequeue",` + stamp + `"sessionId":"x"}` + "\n"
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
		"the same words from before are read": {func() string { return line("queue", text, time.Minute) + line("next", "", 0) + line("user", text, 0) }, false},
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

// While Claude Code compacts, only its screen says that it has a message in its own queue: 2.1.356's.
func TestQueuedOnTheScreen(t *testing.T) {
	t.Parallel()
	const from = "From: Ada Example <ada@example.com> (operator, app)\n"
	long := from + "line 0\nline 1\n" + strings.Repeat("and so on\n", 28)
	all := `
❯ /compact

❯ From: Ada Example <ada@example.com> (operator, app)
  one short

❯ From: Ada Example <ada@example.com> (operator, app)
  line 0
  line 1
  … +28 lines
  ⎿  Queued · ctrl+x ctrl+s to send now

✽ Compacting conversation… (2s)
  ⎿  Tip: something

` + rule + `
❯ Press up to edit queued messages
` + rule
	one := strings.Replace(all, `❯ From: Ada Example <ada@example.com> (operator, app)
  line 0
  line 1
  … +28 lines
`, "", 1)
	for _, x := range []struct {
		what, screen, text string
		is                 bool
	}{
		{"its beginning", all, long, true},
		{"whole", one, from + "one short", true},
		{"another's stands last", all, from + "one short", false},
		{"other words", one, from + "one", false},
		{"more words", one, from + "one short of it", false},
		{"it was sent, not queued", strings.ReplaceAll(one, "Queued", "Done"), from + "one short", false},
		{"its beginning is not on the screen", one[strings.Index(one, "  one short"):], from + "one short", false},
	} {
		if got := queued(x.screen, x.text); got != x.is {
			t.Errorf("%s: %v", x.what, got)
		}
	}
}

// What proves that a message is in, by the lines of the transcript with its words.
func TestArrivedLines(t *testing.T) {
	t.Parallel()
	d, _, _ := leftDesk(t)
	since := time.Now()
	line := func(kind string, at time.Duration) string {
		stamp := since.Add(at).UTC().Format("2006-01-02T15:04:05.000Z")
		if op, ok := strings.CutPrefix(kind, "queue "); ok {
			return fmt.Sprintf(`{"type":"queue-operation","operation":%q,"timestamp":%q,"content":"yes"}`, op, stamp) + "\n"
		}
		return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"yes"}}`, stamp) + "\n"
	}
	const old, now = -time.Minute, time.Second
	for name, x := range map[string]struct {
		lines string
		is    bool
	}{
		"said before, and now":              {line("user", old) + line("user", now), true},
		"only before":                       {line("user", old), false},
		"it waited before, and is read":     {line("queue enqueue", old) + line("queue dequeue", now) + line("user", now), false},
		"and this one waits now":            {line("queue enqueue", old) + line("queue enqueue", now), true},
		"that one was read, this one too":   {line("queue enqueue", old) + line("queue dequeue", now) + line("user", now) + line("user", now), true},
		"both before":                       {line("queue enqueue", old) + line("user", old) + line("user", now), true},
		"it waited, and was taken back":     {line("queue enqueue", now) + line("queue popAll", now), false},
		"it waited, and was removed":        {line("queue enqueue", now) + line("queue remove", now), false},
		"removed to be read between steps":  {line("queue enqueue", now) + line("queue remove", now) + line("user", now), true},
		"a person takes it back to edit it": {line("queue remove", now) + line("queue popAll", now), false},
	} {
		dir := filepath.Join(d.ClaudeDir, "projects", "x")
		if err := os.WriteFile(filepath.Join(dir, d.list(0)[0].Claude+".jsonl"), []byte(x.lines), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := d.arrived(context.Background(), "chat-1", "yes", since); got != x.is {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A transcript that cannot be read proves nothing: it is waited for longer than one that lacks the message.
func TestATranscriptThatCannotBeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, _, _ := leftDesk(t)
	dir := filepath.Join(d.ClaudeDir, "projects", "x")
	f := filepath.Join(dir, d.list(0)[0].Claude+".jsonl")
	if _, read := d.inTranscript(ctx, "chat-1", "hello", time.Now()); !read {
		t.Error("none is there yet, and that is not known")
	}
	if err := os.WriteFile(f, []byte("{}\n"), 0); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	go func() {
		time.Sleep(sayProof + time.Second)
		_ = os.WriteFile(f+".new", fmt.Appendf(nil, `{"type":"user","timestamp":%q,"message":{"content":"hello"}}`+"\n", start.Add(time.Second).UTC().Format(time.RFC3339Nano)), 0o600)
		_ = os.Rename(f+".new", f)
	}()
	if is, err := d.taken(ctx, "chat-1", "hello", "", start); !is || err != nil {
		t.Errorf("after %s: %v, %v", time.Since(start), is, err)
	}
}

// Only what was surely taken out unread is told as that.
func TestFateTaken(t *testing.T) {
	t.Parallel()
	since := time.Now()
	line := func(op, text string, at time.Duration) string {
		return fmt.Sprintf(`{"type":"queue-operation","operation":%q,"timestamp":%q,"content":%q}`+"\n", op, since.Add(at).UTC().Format(time.RFC3339Nano), text)
	}
	attached := fmt.Sprintf(`{"type":"attachment","timestamp":%q,"attachment":{"type":"queued_command","prompt":"yes"}}`+"\n", since.Add(time.Second).UTC().Format(time.RFC3339Nano))
	const old, now = -time.Minute, time.Second
	long := strings.Repeat(line("enqueue", strings.Repeat("x", 1<<20), old), 2)
	for name, x := range map[string]struct {
		lines string
		is    Fate
	}{
		"taken back":                           {line("enqueue", "yes", now) + line("popAll", "", now), FateTaken},
		"taken back, in a long one":            {long + line("enqueue", "yes", now) + line("popAll", "", now), FateTaken},
		"taken back, and sent again":           {line("enqueue", "yes", now) + line("popAll", "", now) + line("enqueue", "yes", now), FateWaits},
		"removed":                              {line("enqueue", "yes", now) + line("remove", "yes", now), FateTaken},
		"removed, maybe the one far back":      {long + line("enqueue", "yes", now) + line("remove", "yes", now), FateWaits},
		"removed, maybe the one before":        {line("enqueue", "yes", old) + line("enqueue", "yes", now) + line("remove", "yes", now), FateWaits},
		"removed to be read":                   {line("enqueue", "yes", now) + line("remove", "yes", now) + attached, FateRead},
		"the one before is removed to be read": {line("enqueue", "yes", old) + line("remove", "yes", now) + attached, FateNone},
		"nothing":                              {"", FateNone},
	} {
		fate, err := FateOf(func(to int64, limit int) ([]byte, int64, error) {
			if to < 0 {
				to = int64(len(x.lines))
			}
			from := max(0, to-int64(limit))
			return []byte(x.lines[from:to]), from, nil
		}, func(s string) bool { return s == "yes" }, since)
		if err != nil || fate != x.is {
			t.Errorf("%s: %v %v, not %v", name, fate, err, x.is)
		}
	}
}
