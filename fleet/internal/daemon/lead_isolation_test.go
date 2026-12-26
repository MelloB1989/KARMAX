package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Leads never run with the agents' caveman setup: no voice, no engine URL from fleetd's own environment, and
// nothing in the lead's command that would add the engine's MCP server or the plugin.
func TestLeadSessionNeverGetsTheCavemanSetup(t *testing.T) {
	// Not parallel: t.Setenv.
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:8787")
	for _, user := range []string{"", "fleetlead"} {
		t.Run("leads.user="+user, func(t *testing.T) {
			f, _, d, _ := projectFleet(t, shopPlan)
			f.cfg.Leads.User, f.cfg.Leads.TokenDir = user, t.TempDir()
			if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
				t.Fatal(err)
			}
			if len(d.created) != 1 {
				t.Fatalf("lead sessions created: %+v", d.created)
			}
			c := d.created[0]
			if !slices.Contains(c.Env, "CAVEMAN_DEFAULT_MODE=off") {
				t.Errorf("lead env lacks CAVEMAN_DEFAULT_MODE=off: %q", c.Env)
			}
			// A bare name is unset by the desk; "ANTHROPIC_BASE_URL=<value>" would pass the engine on.
			if !slices.Contains(c.Env, "ANTHROPIC_BASE_URL") {
				t.Errorf("lead env does not unset ANTHROPIC_BASE_URL: %q", c.Env)
			}
			for _, kv := range c.Env {
				if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.Contains(kv, ":8787") {
					t.Errorf("lead env passes the engine on: %q", kv)
				}
			}
			if c.User != user {
				t.Errorf("lead user = %q, want %q", c.User, user)
			}
			for _, bad := range []string{"mcp", "plugin", "caveman", "settings"} {
				if strings.Contains(strings.ToLower(c.Command), bad) {
					t.Errorf("lead command %q names %s", c.Command, bad)
				}
			}
		})
	}
}
