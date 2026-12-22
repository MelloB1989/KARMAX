package config

import (
	"slices"
	"strings"
	"testing"
)

func TestLeadsEnvIsCheckedAtLoad(t *testing.T) {
	for _, c := range []struct{ kv, err string }{
		{"ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-5-6", ""},
		{"PATH=/opt/node/bin:/usr/bin", ""},
		{"http_proxy=http://192.0.2.1:3128", ""},
		{"EMPTY=", ""},
		{"OPTS=a=b c", ""},
		{"FLEET_TOKEN=s3cret", "FLEET_TOKEN is fleetd's"},
		{"FLEET_ANYTHING=s3cret", "FLEET_ANYTHING is fleetd's"},
		{"FLEETD_URL=s3cret", "FLEETD_URL is fleetd's"},
		{"ANTHROPIC_BASE_URL=s3cret", "ANTHROPIC_BASE_URL is fleetd's"},
		{"ANTHROPIC_API_KEY=s3cret", "ANTHROPIC_API_KEY is fleetd's"},
		{"CLAUDE_CODE_OAUTH_TOKEN=s3cret", "CLAUDE_CODE_OAUTH_TOKEN is fleetd's"},
		{"CAVEMAN_DEFAULT_MODE=s3cret", "CAVEMAN_DEFAULT_MODE is fleetd's"},
		{"HOME=/s3cret", "HOME is fleetd's"},
		{"CLAUDE_CONFIG_DIR=/s3cret", "CLAUDE_CONFIG_DIR is fleetd's"},
		{"s3cret", "want KEY=VALUE"},
		{"=s3cret", "want KEY=VALUE"},
		{"A B=s3cret", "want KEY=VALUE"},
		{`A=s3cret\nB`, "A: want one line"},
	} {
		t.Run(c.kv, func(t *testing.T) {
			got, err := Parse([]byte(example + "leads: {env: [\"X=1\", \"" + c.kv + "\"]}\n"))
			if c.err == "" {
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got.Leads.Env, []string{"X=1", c.kv}) {
					t.Fatalf("leads.env = %q", got.Leads.Env)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "leads: env entry 2: "+c.err) || strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("parse = %v, want %q and no value", err, c.err)
			}
		})
	}
}
