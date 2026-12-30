package fleetctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/hostctl"
)

func TestClaudeTokensCommand(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/claude-tokens": `{"tokens":[{"login":"asha@example.com","state":"ok","expires_at":"2027-12-29T00:00:00Z","pool_told":true,"agent":"agent-03","agent_waits":true},
			{"login":"bela@example.com","state":"ending","expires_at":"2027-01-05T00:00:00Z","pool_told":false}],"orgs_checked":true}`,
		"/v1/claude-tokens/asha@example.com/agent": `{"ok":true,"agent":"agent-03"}`}}
	out, err := fleetctl(t, f, "claude-tokens")
	if err != nil || !strings.Contains(out, "agent-03 (after render and up)") || !strings.Contains(out, "2027-01-05") {
		t.Errorf("%s %v", out, err)
	}
	out, err = fleetctl(t, f, "claude-tokens", "use", "asha@example.com", "agent-03")
	if err != nil || !strings.Contains(out, "fleetctl render, then fleetctl up") || !strings.HasPrefix(f.reqs[1], "PUT /v1/claude-tokens/asha@example.com/agent") {
		t.Errorf("%s %v %v", out, err, f.reqs)
	}
	if _, err = fleetctl(t, f, "claude-tokens", "free", "asha@example.com"); err != nil || !strings.HasPrefix(f.reqs[2], "DELETE /v1/claude-tokens/asha@example.com/agent") {
		t.Errorf("%v %v", err, f.reqs)
	}
	for _, bad := range [][]string{{"use", "asha@example.com"}, {"free"}, {"show", "x"}} {
		if _, err := fleetctl(t, f, append([]string{"claude-tokens"}, bad...)...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func TestUpAsksForARenderOnceALoginChanged(t *testing.T) {
	cfg := &config.Config{StateDir: t.TempDir()}
	if err := os.Mkdir(hostctl.RenderDir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	stampRender(t, cfg.StateDir)
	compose := filepath.Join(hostctl.RenderDir(cfg), "compose.h1.yaml")
	if err := os.WriteFile(compose, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"made-up", ""} { // given, and taken back
		if err := os.Chtimes(compose, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := renderCurrent(cfg, "none"); err != nil {
			t.Errorf("nothing changed: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
		if err := hostctl.GiveLogin(cfg, "agent-01", token); err != nil {
			t.Fatal(err)
		}
		if err := renderCurrent(cfg, "none"); err == nil || !strings.Contains(err.Error(), "run fleetctl render") {
			t.Errorf("a login changed, and up goes on: %v", err)
		}
	}
}
