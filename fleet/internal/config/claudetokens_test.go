package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestClaudeTokens(t *testing.T) {
	read := func(s string) (*Config, error) {
		c := &Config{}
		if err := yaml.Unmarshal([]byte(s), c); err != nil {
			t.Fatal(err)
		}
		return c, c.claudeTokensValidate()
	}
	if c, err := read("{}"); err != nil || c.ClaudeTokens != nil {
		t.Errorf("without the section: %+v, %v", c.ClaudeTokens, err)
	}
	c, err := read("claude_tokens: {required: false}")
	if err != nil {
		t.Fatal(err)
	}
	if k := c.ClaudeTokens; k.Required || k.Pool || len(k.Orgs) != 0 || *k.PoolMinLeft5h != 50 || *k.PoolMinLeftWeek != 40 || *k.OwnerQuiet != 30*time.Minute {
		t.Errorf("defaults: %+v", k)
	}
	if len(c.Warnings) != 0 {
		t.Errorf("warnings %v", c.Warnings)
	}
	if c, err := read("claude_tokens: {required: true}"); err != nil || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "orgs is empty") {
		t.Errorf("required without orgs: %v %v", c.Warnings, err)
	}
	c, err = read("claude_tokens: {required: true, orgs: [0a1b2c3d-made-up], pool: true, pool_min_left_5h: 0, pool_min_left_week: 10, owner_quiet: 0s}")
	if k := c.ClaudeTokens; err != nil || !k.Required || !k.Pool || *k.PoolMinLeft5h != 0 || *k.PoolMinLeftWeek != 10 || *k.OwnerQuiet != 0 || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "pool") {
		t.Errorf("as written: %+v, %v", k, err)
	}
	for in, want := range map[string]string{
		"{orgs: ['a b']}":          "organization id",
		"{pool_min_left_5h: 101}":  "pool_min_left_5h",
		"{pool_min_left_week: -1}": "pool_min_left_week",
		"{pool_min_left_5h: .nan}": "pool_min_left_5h",
		"{owner_quiet: -1m}":       "owner_quiet",
	} {
		if _, err := read("claude_tokens: " + in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
}
