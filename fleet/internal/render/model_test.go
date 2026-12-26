package render

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Every agent and sandbox is told a model its models: list allows, fleet.yaml's when it names one.
func TestEveryAgentIsToldAModelItMayRun(t *testing.T) {
	dir := withSandboxes(t)
	seen := 0
	for _, host := range []string{"kali", "pc2"} {
		for name, s := range loadCompose(t, filepath.Join(dir, "compose."+host+".yaml")).Services {
			if s.Environment["FLEET_AGENT"] == "" {
				continue
			}
			seen++
			if m := s.Environment["FLEET_MODEL"]; !slices.Contains([]string{"opus", "sonnet"}, m) {
				t.Errorf("%s: FLEET_MODEL = %q", name, m)
			}
		}
	}
	if seen < 3 {
		t.Fatalf("%d agents seen", seen)
	}
	if m := loadCompose(t, filepath.Join(dir, "compose.pc2.yaml")).Services["agent-10"].Environment["FLEET_MODEL"]; m != "sonnet" {
		t.Errorf("the sandbox with no models: list gets %q, want sonnet", m)
	}
}

// A guest does read a sandbox's terminal: only the fleet's own agents are told that nobody does.
func TestASandboxIsNotToldThatNobodyReadsItsTerminal(t *testing.T) {
	c := cfg(t)
	const line = "Nobody reads the text in your terminal"
	own, err := Brief(c, "agent-01")
	if err != nil || !strings.Contains(own, line) {
		t.Fatalf("agent-01's brief lacks the rule (%v)", err)
	}
	a := c.Agents["agent-01"]
	a.Sandbox = true
	c.Agents["agent-01"] = a
	lent, err := Brief(c, "agent-01")
	if err != nil || strings.Contains(lent, line) || strings.Contains(lent, "megacave") {
		t.Errorf("a sandbox's brief has the voice rule (%v)", err)
	}
}
