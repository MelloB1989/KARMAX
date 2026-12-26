package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// engineRun starts agent-run with a fake fleetctl whose engine is healthy or
// fails, and returns what slot 1's claude was started with, the fleetctl
// calls, and ~/.claude.json's MCP servers.
func engineRun(t *testing.T, healthy bool, env ...string) (started map[string]string, calls string, mcp map[string]json.RawMessage, l *local) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed (it is in the image)")
	}
	l = newLocal(t)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(l.bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("claude", `#!/bin/bash
if [ "$1" = agents ]; then echo '[]'; exit 0; fi
f="$HOME/started"
{ echo "args=$*"; env | grep -E '^(FLEET_SLOT|ANTHROPIC_BASE_URL)=' | sort; } > "$f.tmp" && mv "$f.tmp" "$f"
exec sleep 300
`)
	ok := ""
	if healthy {
		ok = "1"
	}
	write("fleetctl", `#!/bin/sh
echo "$*" >> "$HOME/fleetctl.calls"
ok=`+ok+`
case "$1 $2" in
  "engine serve") [ -n "$ok" ] && exec sleep 300; echo "engine: cannot bind" >&2; exit 1 ;;
  "engine status") [ -n "$ok" ] ;;
esac
`)
	code := t.TempDir()
	if err := os.Mkdir(filepath.Join(code, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := agentRun(t)
	cmd.Env = append(append(os.Environ(), "FLEET_AGENT=agent-03", "FLEET_SLOTS=1", "FLEET_CODE="+code, "ANTHROPIC_BASE_URL="), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]string {
		b, err := os.ReadFile(filepath.Join(l.home, "started"))
		if err != nil {
			return nil
		}
		out := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			k, v, _ := strings.Cut(line, "=")
			out[k] = v
		}
		return out
	}
	for i := 0; i < 150 && started == nil; i++ {
		time.Sleep(100 * time.Millisecond)
		started = read()
	}
	if started == nil {
		t.Fatal("slot 1's claude never started")
	}
	b, _ := os.ReadFile(filepath.Join(l.home, "fleetctl.calls"))
	var cj struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	cjb, _ := os.ReadFile(filepath.Join(l.home, ".claude.json"))
	_ = json.Unmarshal(cjb, &cj)
	return started, string(b), cj.MCPServers, l
}

func TestAgentRunPointsClaudeAtAHealthyEngine(t *testing.T) {
	// Not parallel: engineRun sets env with t.Setenv.
	started, calls, mcp, _ := engineRun(t, true)
	if got := started["ANTHROPIC_BASE_URL"]; got != "http://127.0.0.1:8787" {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want the engine", got)
	}
	if !strings.Contains(calls, "engine serve --home ") {
		t.Errorf("engine never started; fleetctl calls:\n%s", calls)
	}
	var srv struct {
		Command string
		Args    []string
	}
	_ = json.Unmarshal(mcp["caveman"], &srv)
	if srv.Command != "fleetctl" || !strings.HasPrefix(strings.Join(srv.Args, " "), "engine mcp") {
		t.Errorf("mcpServers.caveman = %s", mcp["caveman"])
	}
	if _, ok := mcp["fleet"]; !ok {
		t.Error("mcpServers.fleet lost")
	}
}

// An engine that will not start must not stop the sessions: they start
// without ANTHROPIC_BASE_URL, and engine.down says why.
func TestAgentRunStartsSessionsWithoutAnUnhealthyEngine(t *testing.T) {
	// Not parallel: engineRun sets env with t.Setenv.
	t0 := time.Now()
	started, _, _, l := engineRun(t, false)
	if got, ok := started["ANTHROPIC_BASE_URL"]; ok && got != "" {
		t.Errorf("ANTHROPIC_BASE_URL = %q with the engine down", got)
	}
	if d := time.Since(t0); d > 12*time.Second {
		t.Errorf("sessions waited %s on a failing engine", d)
	}
	if fi, err := os.Stat(l.work); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the work folder: %v %v, want it closed to a chat's user", fi.Mode(), err)
	}
	b, _ := os.ReadFile(filepath.Join(l.home, ".claude", "fleet", "events.jsonl"))
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct{ Event, Detail string }
		if json.Unmarshal([]byte(line), &e) == nil && e.Event == "engine.down" {
			found = true
			if !strings.Contains(e.Detail, "cannot bind") {
				t.Errorf("engine.down detail %q, want the engine's error", e.Detail)
			}
		}
	}
	if !found {
		t.Errorf("no engine.down event in:\n%s", b)
	}
}

func TestAgentRunEngineKillSwitch(t *testing.T) {
	// Not parallel: engineRun sets env with t.Setenv.
	for name, setup := range map[string]func(work string) []string{
		"env": func(string) []string { return []string{"FLEET_ENGINE=off"} },
		"file": func(work string) []string {
			_ = os.WriteFile(filepath.Join(work, ".engine-off"), nil, 0o644)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			// The file must exist before agent-run starts: newLocal makes the
			// work dir, so set FLEET_WORK to one made here.
			work := t.TempDir()
			env := append(setup(work), "FLEET_WORK="+work)
			started, calls, mcp, _ := engineRun(t, true, env...)
			if got := started["ANTHROPIC_BASE_URL"]; got != "" {
				t.Errorf("ANTHROPIC_BASE_URL = %q with the engine switched off", got)
			}
			if strings.Contains(calls, "engine serve") {
				t.Errorf("engine started with the kill switch on:\n%s", calls)
			}
			if _, ok := mcp["caveman"]; ok {
				t.Error("mcpServers.caveman registered with the engine off")
			}
		})
	}
}
