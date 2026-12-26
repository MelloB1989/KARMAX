package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShippedSettingsKeepTheVoice(t *testing.T) {
	t.Parallel()
	var s struct {
		AwaySummary *bool `json:"awaySummaryEnabled"`
		Hooks       map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(readPkg(t, "home/settings.json"), &s); err != nil {
		t.Fatal(err)
	}
	if s.AwaySummary == nil || *s.AwaySummary {
		t.Error("awaySummaryEnabled is not false: Claude Code writes an English recap after a turn")
	}
	for _, ev := range []string{"Stop", "UserPromptSubmit", "SessionEnd"} {
		n := 0
		for _, h := range s.Hooks[ev][0].Hooks {
			if h.Command == "/opt/fleet/voice.sh" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s runs voice.sh %d times, want once", ev, n)
		}
	}
	if !strings.Contains(string(readPkg(t, "Dockerfile")), " packaging/fleet/home/voice.sh ") {
		t.Error("the image has no voice.sh")
	}
}

func TestTheVoiceHookRemindsOnceAfterAnEnglishLastMessage(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed (it is in the image)")
	}
	home := t.TempDir()
	run := func(event, sid, text string, env ...string) string {
		t.Helper()
		in, _ := json.Marshal(map[string]string{"hook_event_name": event, "session_id": sid, "last_assistant_message": text})
		cmd := exec.Command("sh", "../../../packaging/fleet/home/voice.sh")
		cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "FLEET_AGENT=agent-03", "CAVEMAN_DEFAULT_MODE=megacave"}, env...)
		cmd.Stdin = strings.NewReader(string(in))
		out, err := cmd.Output() // exit 0 always: a Stop hook that exits 2 blocks the stop
		if err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		return string(out)
	}
	const english = "I fixed the bug and reported it."
	for text, reminded := range map[string]bool{
		english:  true,
		"事畢，已報。": false,
		"`Add` 已改，`go test ./internal/daemon` 皆過。":                    false,
		"事畢。\n```\nfunc Add(a, b int) int { return a + b }\n```":      false,
		"The fix is in `add.go`; 已報 and the tests pass on my branch.": true,
		"": false,
	} {
		if out := run("Stop", "s1", text); out != "" {
			t.Errorf("the Stop hook of %q says %q", text, out)
		}
		out := run("UserPromptSubmit", "s1", "")
		if (out != "") != reminded || strings.Count(out, "\n") > 1 {
			t.Errorf("after %q the reminder is %q", text, out)
		}
		if again := run("UserPromptSubmit", "s1", ""); again != "" {
			t.Errorf("reminded twice after %q", text)
		}
	}

	// Sessions that never get another prompt leave nothing behind.
	marks := func() (n int) {
		_ = filepath.WalkDir(filepath.Join(home, ".claude"), func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	for _, sid := range []string{"e1", "e2", "e3"} {
		run("Stop", sid, english) // killed: no SessionEnd
	}
	if n := marks(); n != 1 {
		t.Errorf("%d files after three killed sessions, want the last one's alone", n)
	}
	run("Stop", "e4", english)
	run("SessionEnd", "e4", "")
	if n := marks(); n != 0 {
		t.Errorf("%d files after the session ended, want none", n)
	}
	// Each slot has its own.
	run("Stop", "k1", english)
	run("Stop", "k2", "事畢。", "FLEET_SLOT=2")
	if out := run("UserPromptSubmit", "k1", ""); out == "" {
		t.Error("slot 2's turn took slot 1's mark")
	}

	// Another session's, a lead's, a sandbox's and one switched to normal mode.
	run("Stop", "s1", english)
	if out := run("UserPromptSubmit", "s2", ""); out != "" {
		t.Errorf("session s2 is told of s1's turn: %q", out)
	}
	for _, env := range []string{"CAVEMAN_DEFAULT_MODE=off", "FLEET_SANDBOX=1", "FLEET_AGENT="} {
		run("Stop", "s3", english, env)
		if out := run("UserPromptSubmit", "s3", ""); out != "" {
			t.Errorf("with %s: %q", env, out)
		}
	}
	modes := filepath.Join(home, ".claude", ".caveman-sessions")
	if err := os.MkdirAll(modes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modes, "s4.mode"), []byte("off"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("Stop", "s4", english)
	if out := run("UserPromptSubmit", "s4", ""); out != "" {
		t.Errorf("a session in normal mode: %q", out)
	}
}
