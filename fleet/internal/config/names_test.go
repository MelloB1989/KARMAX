package config

import (
	"slices"
	"strings"
	"testing"
)

const namesBase = `
home: /home/op
hosts: {box-a: {exec: [docker]}}
orchestrator: {host: box-a, token_env: O}
agents: {agent-03: {host: box-a, token_env: T3}}
`

func TestNamesAreHostNamesAlone(t *testing.T) {
	for _, bad := range []string{"*.example.com", "*", "http://fleet.example.com", "fleet.example.com:7878", "fleet.example.com/x", "", "a b", ".example.com", "100.64.0.1", "::1", "-x"} {
		if _, err := Parse([]byte(namesBase + "names: ['" + bad + "']\n")); err == nil || !strings.Contains(err.Error(), "names: ") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	c, err := Parse([]byte(namesBase + "names: [Fleet.Example.com., fleet_1, fleet]\nlisten: LocalHost:7878\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.OwnNames(); !slices.Equal(got, []string{"fleet", "fleet.example.com", "fleet_1", "host.docker.internal", "localhost"}) {
		t.Errorf("%q", got)
	}
}

func TestTheShippedExampleNeedsNoNames(t *testing.T) {
	c, err := Load("../../../packaging/fleet/fleet.yaml.example")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.OwnNames(); !slices.Equal(got, []string{"host.docker.internal"}) {
		t.Errorf("%q", got)
	}
}
