package harness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Each session is told its own name, also when many start at once from one
// shared environment.
func TestEachSessionGetsItsOwnEnvironment(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fakeclaude.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/bash\necho \"$ACTOR|$MAX_THINKING_TOKENS\" > \"$PWD/actor\"\n"+
		"while IFS= read -r line; do\n"+
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n"+
		"done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sup := homelessSupervisor(t, bin, newMemStore(), t.TempDir(), func(c *Config) {
		c.Env = append(make([]string, 0, len(c.Env)+16), c.Env...) // room that an append would share
		c.Env = append(c.Env, "ACTOR=nobody")
		c.SessionEnv = func(key, kind, _ string) []string { return []string{"ACTOR=" + kind + ":" + key} }
	})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			key, work := fmt.Sprint("s", i), filepath.Join(dir, fmt.Sprint("w", i))
			if _, err := sup.SendWith(context.Background(), key, "chat", "hi", Options{Workdir: work}); err != nil {
				t.Error(err)
				return
			}
			got, err := os.ReadFile(filepath.Join(work, "actor"))
			if err != nil || !strings.HasPrefix(string(got), "chat:"+key+"|") {
				t.Errorf("%s is told it is %q (%v)", key, got, err)
			}
		})
	}
	wg.Wait()
}
