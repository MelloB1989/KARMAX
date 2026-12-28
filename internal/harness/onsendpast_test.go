package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A session that starts over is told its past again, and that turn is heard of
// as the first of a new conversation.
func TestASessionStartedOverIsHeardOfAndToldItsPast(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "heard")
	bin := filepath.Join(dir, "claude")
	script := "#!/bin/bash\ncase \" $* \" in *' --resume '*) echo 'No conversation found with session ID: x' >&2; exit 1;; esac\n" +
		"while IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> " + log + "\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"usage\":{}}'\ndone\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st := newMemStore()
	sup := supervisorWith(t, bin, st)
	var turns []int
	sup.cfg.OnSend = func(ctx context.Context, key string) context.Context {
		rec, _ := st.GetHarnessSession(key)
		turns = append(turns, rec.Turns)
		return ctx
	}
	opt := Options{Past: func(string) string { return "THE-PAST" }}
	for range 2 {
		if _, err := sup.SendWith(context.Background(), "chat:a", "chat", "hi", opt); err != nil {
			t.Fatal(err)
		}
	}
	sup.Close("chat:a")
	if _, err := sup.SendWith(context.Background(), "chat:a", "chat", "again", opt); err != nil {
		t.Fatal(err)
	}
	heard, _ := os.ReadFile(log)
	if lines := strings.Split(strings.TrimSpace(string(heard)), "\n"); len(lines) != 3 || !strings.Contains(lines[0], "THE-PAST") ||
		strings.Contains(lines[1], "THE-PAST") || !strings.Contains(lines[2], "THE-PAST") {
		t.Errorf("told: %s", heard)
	}
	if len(turns) < 3 || turns[len(turns)-1] != 0 {
		t.Errorf("heard of turns %v, want the last as a first one", turns)
	}
}
