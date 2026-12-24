package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A session started a second time, because systemd refused its scope, is told
// the same as the first.
func TestASessionRetriedWithoutItsScopeKeepsItsOwnEnvironment(t *testing.T) {
	onPath(t, map[string]string{
		"systemd-run": "echo 'Failed to start transient scope unit: Access denied' >&2\nexit 1\n",
		"systemctl":   "exit 0\n",
		"fakeclaude": "echo \"$ACTOR\" > \"$PWD/actor\"\nwhile IFS= read -r line; do\n" +
			"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\ndone\n",
	})
	sup := New(Config{
		Binary: "fakeclaude", WorkdirRoot: t.TempDir(), MaxLive: 4, Env: append(os.Environ(), "ACTOR=nobody"),
		SessionEnv: func(key, _, _ string) []string { return []string{"ACTOR=" + key} },
		Policies:   map[string]Policy{"task": {TurnTimeout: 5 * time.Second}},
		Limits:     Limits{CPUQuota: "150%"},
		ScopeCheck: func(context.Context, []string) error { return nil },
		Systemctl:  runSystemctl,
	}, newMemStore(), NewBreaker(0.95, nil), &recLog{}, nil)
	t.Cleanup(sup.Shutdown)

	work := t.TempDir()
	if _, err := sup.SendWith(context.Background(), "t1", "task", "hi", Options{Workdir: work}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(work, "actor")); err != nil || strings.TrimSpace(string(got)) != "t1" {
		t.Errorf("the retried session is told it is %q (%v)", got, err)
	}
}
