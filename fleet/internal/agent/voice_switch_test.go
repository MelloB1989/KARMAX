package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const shippedVoice = `{"model":"keep","env":{"CAVEMAN_DEFAULT_MODE":"megacave","DO_NOT_TRACK":"1"}}`

func (l *local) read(rel string) string {
	b, _ := os.ReadFile(filepath.Join(l.home, rel))
	return string(b)
}

func (l *local) mode() string {
	l.t.Helper()
	var s struct {
		Model string            `json:"model"`
		Env   map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(l.read(".claude/settings.json")), &s); err != nil {
		l.t.Fatal(err)
	}
	if s.Model != "keep" || s.Env["DO_NOT_TRACK"] != "1" {
		l.t.Fatalf("other settings were lost: %+v", s)
	}
	return s.Env["CAVEMAN_DEFAULT_MODE"]
}

func (l *local) stale() bool {
	l.t.Helper()
	o, err := l.a.Observe(context.Background(), time.Now())
	if err != nil {
		l.t.Fatal(err)
	}
	return o.StaleVoice
}

func TestAFreshSessionStartsInTheVoiceOfFleetYAMLAndBack(t *testing.T) {
	// Not parallel: newLocal sets env with t.Setenv.
	l := newLocal(t)
	ctx := context.Background()
	l.file(".claude/settings.json", shippedVoice)
	l.file(".claude/CLAUDE.md", "old brief")
	sibling := *l.a
	sibling.Slot = 2

	l.a.Voice, l.a.Brief = "megacave", "newer megacave brief"
	if l.stale() {
		t.Fatal("a session from before the setting is not megacave")
	}
	if err := l.a.Fresh(ctx); err != nil {
		t.Fatal(err)
	}
	if l.read(".claude/settings.json") != shippedVoice || l.read(".claude/CLAUDE.md") != "old brief" {
		t.Fatal("the default voice touched the container's files")
	}

	l.startPaneOn("main-2", "agent-03:2", "s2")
	l.a.Voice, l.a.Brief = "english", "english 'brief'\n"
	sibling.Voice, sibling.Brief = l.a.Voice, l.a.Brief
	if !l.stale() {
		t.Fatal("a megacave session is not stale once english is wanted")
	}
	if err := l.a.Restart(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if l.mode() != "megacave" || !l.stale() {
		t.Fatal("resuming a session switched its voice")
	}
	if err := l.a.Fresh(ctx); err != nil {
		t.Fatal(err)
	}
	if l.mode() != "off" || l.read(".claude/CLAUDE.md") != "english 'brief'\n" || l.stale() {
		t.Fatalf("after a fresh start: mode %q, brief %q, stale %v", l.mode(), l.read(".claude/CLAUDE.md"), l.stale())
	}
	if exec.Command("tmux", "has-session", "-t", "=main-2").Run() != nil {
		t.Fatal("the sibling's pane was killed")
	}
	if o, err := sibling.Observe(ctx, time.Now()); err != nil || !o.StaleVoice {
		t.Fatalf("the sibling's open session counts as switched: %v", err)
	}

	l.a.Voice, l.a.Brief = "megacave", "megacave brief"
	if !l.stale() {
		t.Fatal("no way back")
	}
	if err := l.a.Fresh(ctx); err != nil {
		t.Fatal(err)
	}
	if l.mode() != "megacave" || l.read(".claude/CLAUDE.md") != "megacave brief" || l.stale() {
		t.Fatal("the way back did not restore megacave")
	}
}

// A recreated container comes up in its voice before fleetd starts anything in it.
func TestAgentRunSetsThePluginsModeFromTheVoice(t *testing.T) {
	// Not parallel: newLocal sets env with t.Setenv.
	for voice, want := range map[string]string{"": "megacave", "english": "off"} {
		l := newLocal(t)
		opt, code := t.TempDir(), t.TempDir()
		_ = os.MkdirAll(filepath.Join(opt, "skills"), 0o755)
		_ = os.Mkdir(filepath.Join(code, "repo"), 0o755)
		// agent-run copies /opt/fleet/settings.json, where there is one, over this.
		l.file(".claude/settings.json", shippedVoice)
		cmd := agentRun(t)
		cmd.Env = append(os.Environ(), "FLEET_AGENT=agent-03", "FLEET_CODE="+code, "FLEET_OPT="+opt, "FLEET_VOICE="+voice)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && l.read(".claude.json") == ""; i++ { // written after the settings
			time.Sleep(100 * time.Millisecond)
		}
		var s struct{ Env map[string]string }
		if err := json.Unmarshal([]byte(l.read(".claude/settings.json")), &s); err != nil {
			t.Fatal(err)
		}
		if got := s.Env["CAVEMAN_DEFAULT_MODE"]; got != want {
			t.Errorf("FLEET_VOICE=%q: mode %q, want %q", voice, got, want)
		}
	}
}
