package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func TestParseDeployDecisionTakesTheLastActionLine(t *testing.T) {
	d := parseDeployDecision("fetching\naction=wait sha=aaa ci=pending\nnoise\naction=deploy sha=bbb ci=success daemon=1\n")
	if d["action"] != "deploy" || d["sha"] != "bbb" || d["daemon"] != "1" {
		t.Fatalf("got %v", d)
	}
	if parseDeployDecision("no decision here") != nil {
		t.Fatal("a check that printed no action= line must not parse")
	}
}

// fakeDeployScript writes a script that answers check with decision and
// records its arguments to a file.
func fakeDeployScript(t *testing.T, decision string) (script, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script = filepath.Join(dir, "deploy")
	body := "#!/bin/sh\necho \"$@\" >> " + calls + "\n" +
		"if [ \"$1\" = check ]; then echo '" + decision + "'; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, calls
}

func TestDeployWatchLaunchesOnlyOnADeployDecision(t *testing.T) {
	for _, tc := range []struct {
		decision string
		want     string
	}{
		{"action=wait sha=abc ci=pending", "check\n"},
		{"action=none sha=abc", "check\n"},
		{"action=deploy sha=abc ci=success", "check\nlaunch abc\n"},
	} {
		script, calls := fakeDeployScript(t, tc.decision)
		w := &deployWatch{script: script, log: zap.NewNop()}
		if err := w.run(context.Background()); err != nil {
			t.Fatalf("%s: %v", tc.decision, err)
		}
		got, _ := os.ReadFile(calls)
		if string(got) != tc.want {
			t.Errorf("%s: calls %q, want %q", tc.decision, got, tc.want)
		}
	}
}

func TestDeployWatchFailsWhenTheCheckFails(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "deploy")
	os.WriteFile(script, []byte("#!/bin/sh\necho 'git fetch failed' >&2\nexit 3\n"), 0o755)
	w := &deployWatch{script: script, log: zap.NewNop()}
	err := w.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "git fetch failed") {
		t.Fatalf("want the check's output in the error, got %v", err)
	}
}
