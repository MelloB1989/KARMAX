package main

import "testing"

func TestWorkHasTheHooksAndTheRoutes(t *testing.T) {
	names := map[string]int{}
	for _, c := range workCmd().Commands() {
		names[c.Name()]++
	}
	for _, want := range []string{"map", "hook", "hooks", "routes", "mark", "install"} {
		if names[want] != 1 {
			t.Errorf("%d commands named %q", names[want], want)
		}
	}
}
