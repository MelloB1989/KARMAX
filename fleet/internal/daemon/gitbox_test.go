package daemon

import (
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

func TestGitSandboxIsForCodeLocalAgentsWrite(t *testing.T) {
	t.Parallel()
	hosts := map[string]config.Host{"home": {Exec: []string{"docker"}}, "pc2": {Exec: []string{"docker", "--context", "pc2"}, FleetdURL: "http://192.0.2.10:7879"}}
	for _, c := range []struct {
		name    string
		agents  map[string]config.Agent
		orch    config.Orchestrator
		writers []string
	}{
		{"a local agent", map[string]config.Agent{"agent-01": {Host: "home"}, "agent-02": {Host: "pc2"}}, config.Orchestrator{}, []string{"agent-01"}},
		{"remote agents only", map[string]config.Agent{"agent-02": {Host: "pc2"}}, config.Orchestrator{}, nil},
		{"a local sandbox agent", map[string]config.Agent{"agent-03": {Host: "home", Sandbox: true}}, config.Orchestrator{}, nil},
		{"the orchestrator's container", nil, config.Orchestrator{Host: "home", Container: "karmax-brain"}, []string{"karmax-brain"}},
		{"a native orchestrator", nil, config.Orchestrator{Host: "home", Container: "karmax-brain", Native: true}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.Config{Code: "/srv/code", Image: "fleet:1", UID: 1000, GID: 1000, Hosts: hosts, Agents: c.agents,
				Orchestrator: c.orch, HideFromAgents: []string{"secrets"}}
			untrusted, box, writers := gitSandbox(cfg)
			if !slices.Equal(writers, c.writers) {
				t.Errorf("writers = %v, want %v", writers, c.writers)
			}
			if want := len(c.writers) > 0; (len(untrusted) == 1 && untrusted[0] == "/srv/code") != want {
				t.Errorf("untrusted = %v", untrusted)
			}
			if !slices.Equal(box.Docker, []string{"docker"}) || box.User != "1000:1000" || box.Image != "fleet:1" ||
				!slices.Equal(box.Hide, []string{"/srv/code/secrets"}) {
				t.Errorf("box = %+v", box)
			}
		})
	}
}
