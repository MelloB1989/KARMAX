package config

import (
	"strings"
	"testing"
)

func TestDevpods(t *testing.T) {
	on := map[string]BuildHost{"pods": {Exec: []string{"docker"}, Disabled: true}}
	var off Config
	if err := off.devpodsValidate(); err != nil || off.Devpods.On() {
		t.Errorf("off by default: %v", err)
	}
	for want, c := range map[string]Config{
		"not in build_hosts":       {Devpods: Devpods{Host: "pods"}},
		"disabled: true":           {Devpods: Devpods{Host: "pods"}, BuildHosts: map[string]BuildHost{"pods": {}}},
		"want max":                 {Devpods: Devpods{Host: "pods", Max: -1}, BuildHosts: on},
		"no agent has the account": {Devpods: Devpods{Host: "pods", Accounts: []string{"x"}}, BuildHosts: on},
	} {
		if err := c.devpodsValidate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	c := Config{Devpods: Devpods{Host: "pods"}, BuildHosts: on}
	if err := c.devpodsValidate(); err != nil {
		t.Fatal(err)
	}
	if d := c.Devpods; d.Max != 12 || d.PerAccount != 2 || d.MemGB != 3 || d.DiskGB != 5 || d.CPU != 2 || d.CPUShare != 0.5 || d.Processes != 512 {
		t.Errorf("defaults %+v", d)
	}
}
