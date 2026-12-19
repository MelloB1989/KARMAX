package chatlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLines(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The tail keeps what was said and drops tool output, where keys and file contents live.
func TestTheTailKeepsProseAndDropsToolOutput(t *testing.T) {
	p := writeLines(t,
		`{"type":"user","timestamp":"2026-12-19T08:00:00Z","cwd":"/work/api","gitBranch":"main","message":{"content":"is the deploy fixed?"}}`,
		`{"type":"assistant","timestamp":"2026-12-19T08:00:05Z","message":{"content":[{"type":"text","text":"Checking."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cat .env"}}]}}`,
		`{"type":"user","timestamp":"2026-12-19T08:00:06Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"SECRET=abc"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-19T08:00:09Z","message":{"content":[{"type":"text","text":"Fixed in PR 12, deploying now."}]}}`,
		`{"type":"assistant","isSidechain":true,"timestamp":"2026-12-19T08:00:10Z","message":{"content":[{"type":"text","text":"subagent chatter"}]}}`,
		`{"type":"user","isMeta":true,"timestamp":"2026-12-19T08:00:11Z","message":{"content":"meta"}}`,
		`{"type":"user","timestamp":"2026-12-19T08:00:12Z","message":{"content":"<command-name>/clear</command-name>"}}`,
		`{"type":"ai-title","aiTitle":"Fix the deploy","timestamp":"2026-12-19T08:00:13Z"}`,
		`{"type":"assistant","timestamp":"2026-12-19T08:00:14Z","message":{"content":[{"type":"text","text":"half wri`,
	)
	tail, err := ReadTail(p, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Said) != 2 {
		t.Fatalf("kept %d turns, want the question and the merged answer: %+v", len(tail.Said), tail.Said)
	}
	if tail.Said[0].Text != "is the deploy fixed?" || tail.Said[1].Role != "assistant" {
		t.Errorf("turns = %+v", tail.Said)
	}
	if !strings.Contains(tail.Said[1].Text, "Checking.") || !strings.Contains(tail.Said[1].Text, "Fixed in PR 12") {
		t.Errorf("the assistant's prose either side of a tool call was not kept as one turn: %q", tail.Said[1].Text)
	}
	for _, s := range tail.Said {
		if strings.Contains(s.Text, "SECRET") || strings.Contains(s.Text, "subagent") || strings.Contains(s.Text, "command-name") {
			t.Errorf("kept something that is not prose: %q", s.Text)
		}
	}
	if tail.Title != "Fix the deploy" || tail.Cwd != "/work/api" || tail.Branch != "main" {
		t.Errorf("title/cwd/branch = %q %q %q", tail.Title, tail.Cwd, tail.Branch)
	}
	if got := tail.Last.Format("15:04:05"); got != "08:00:13" {
		t.Errorf("last activity %s, want the newest complete line", got)
	}
}

// Reading from the middle of a file starts at the next whole line.
func TestTheTailStartsAtAWholeLine(t *testing.T) {
	first := `{"type":"user","timestamp":"2026-12-19T08:00:00Z","message":{"content":"` + strings.Repeat("x", 500) + `"}}`
	last := `{"type":"user","timestamp":"2026-12-19T09:00:00Z","message":{"content":"latest ask"}}`
	p := writeLines(t, first, last)
	tail, err := ReadTail(p, int64(len(last)+40))
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Said) != 1 || tail.Said[0].Text != "latest ask" {
		t.Fatalf("turns = %+v, want only the whole last line", tail.Said)
	}
}
