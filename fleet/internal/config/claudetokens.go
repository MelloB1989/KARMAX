package config

import (
	"fmt"
	"regexp"
	"time"
)

// ClaudeTokens are the company's Claude tokens, one per person (docs/CLAUDE-TOKENS.md): off while fleet.yaml has no such section.
type ClaudeTokens struct {
	// Required has a client ask each person for a token. It does not decide whether one may be given.
	Required bool `yaml:"required"`
	// Orgs are the only organization ids whose tokens are taken; none is no check.
	Orgs []string `yaml:"orgs"`
	// Pool has clients tell people that the fleet works on their tokens too, and takes only what those gave who were told.
	// The lending itself is not built; the limits below are read and checked for it.
	Pool bool `yaml:"pool"`
	// PoolMinLeft5h and PoolMinLeftWeek are the percent of a window that must be left for the fleet to use a token; default 50 and 40.
	PoolMinLeft5h   *float64 `yaml:"pool_min_left_5h"`
	PoolMinLeftWeek *float64 `yaml:"pool_min_left_week"`
	// OwnerQuiet is how long a token's owner had no turn in their devpod before the fleet uses it; default 30m.
	OwnerQuiet *time.Duration `yaml:"owner_quiet"`
}

var orgID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{7,63}$`)

func (c *Config) claudeTokensValidate() error {
	t := c.ClaudeTokens
	if t == nil {
		return nil
	}
	for _, o := range t.Orgs {
		if !orgID.MatchString(o) {
			return fmt.Errorf("claude_tokens: orgs: %q is no organization id", o)
		}
	}
	for _, d := range []struct {
		name string
		v    **float64
		def  float64
	}{{"pool_min_left_5h", &t.PoolMinLeft5h, 50}, {"pool_min_left_week", &t.PoolMinLeftWeek, 40}} {
		if *d.v == nil {
			*d.v = &d.def
		}
		if v := **d.v; !(v >= 0 && v <= 100) {
			return fmt.Errorf("claude_tokens: %s: want a percentage from 0 to 100", d.name)
		}
	}
	if t.Required && len(t.Orgs) == 0 {
		c.Warnings = append(c.Warnings, "claude_tokens: required is true and orgs is empty: a token of any Claude account is taken, a private one too. Name the company's organization id in orgs")
	}
	if t.Pool {
		c.Warnings = append(c.Warnings, "claude_tokens: pool is true: clients tell people of it, but this fleetd does not work on their tokens yet")
	}
	if t.OwnerQuiet == nil {
		d := 30 * time.Minute
		t.OwnerQuiet = &d
	}
	if *t.OwnerQuiet < 0 {
		return fmt.Errorf("claude_tokens: owner_quiet: want 0 or more")
	}
	return nil
}
