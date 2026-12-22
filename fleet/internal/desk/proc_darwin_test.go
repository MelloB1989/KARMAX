//go:build darwin

package desk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// A session file is its process's when its procStart, as Claude Code writes
// it on macOS, is within a second of the process's start.
func TestSessionOfDarwin(t *testing.T) {
	t.Parallel()
	pid := os.Getpid()
	k, ok := kinfo(pid)
	if !ok {
		t.Fatal("no kinfo for this process")
	}
	start := int64(k.Proc.P_starttime.Sec)
	m := &Manager{ClaudeDir: t.TempDir()}
	os.MkdirAll(filepath.Join(m.ClaudeDir, "sessions"), 0o700)
	b, err := os.ReadFile("testdata/session-darwin.json")
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		skew int64
		want bool
	}{{0, true}, {1, true}, {-1, true}, {3, false}} {
		file["pid"], file["procStart"] = pid, lstart(start+c.skew)
		b, _ := json.Marshal(file)
		if err := os.WriteFile(filepath.Join(m.ClaudeDir, "sessions", strconv.Itoa(pid)+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, got := m.sessionOf(pid); got != c.want {
			t.Errorf("procStart %+ds: sessionOf = %v, want %v", c.skew, got, c.want)
		}
	}
}

func TestProcTableDarwin(t *testing.T) {
	t.Parallel()
	scanProcs()
	tb := procTable()
	if len(tb.list) == 0 || len(tb.kids[1]) == 0 {
		t.Fatalf("process table: %d processes, %d under launchd", len(tb.list), len(tb.kids[1]))
	}
	if bootID() == "" {
		t.Error("no boot id")
	}
}
