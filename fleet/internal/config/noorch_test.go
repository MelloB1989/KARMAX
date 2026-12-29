package config

import (
	"slices"
	"strings"
	"testing"
)

func TestAFleetWithoutAnOrchestrator(t *testing.T) {
	const rest = "\nhosts: {kali: {exec: [docker]}}\nagents: {agent-01: {host: kali, token_env: T}}"
	warned := func(c *Config) bool {
		return slices.ContainsFunc(c.Warnings, func(w string) bool { return strings.Contains(w, "orchestrator.none") })
	}
	c, err := Parse([]byte("home: /h\norchestrator: {none: true}" + rest))
	if err != nil {
		t.Fatal(err)
	}
	if o := c.Orchestrator; o.Name != "" || !o.Native || warned(c) {
		t.Fatalf("%+v %q", o, c.Warnings)
	}
	for in, want := range map[string]bool{"{native: true, host: kali}": true, "{native: true, host: kali, name: boss}": false, "{host: kali, token_env: O}": false} {
		c, err := Parse([]byte("home: /h\norchestrator: " + in + rest))
		if err != nil || c.Orchestrator.Name == "" || warned(c) != want {
			t.Errorf("%s: %v %+v", in, err, c)
		}
	}
	if _, err := Parse([]byte("home: /h\norchestrator: {none: true, name: boss}" + rest)); err == nil {
		t.Error("none and a name are taken together")
	}
}
