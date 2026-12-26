package fleetctl

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/render"
)

// stampRender marks state's render as made by this fleetctl.
func stampRender(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(state+"/render/"+render.StampFile, []byte(render.Stamp()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A new fleetctl (a new brief template, say) with fleet.yaml unchanged: up
// would restart the agents on the old CLAUDE.md. It refuses, as for a changed
// fleet.yaml, whether the old fleetctl stamped its render or was too old to.
func TestUpRefusesARenderByAnotherFleetctl(t *testing.T) {
	for name, stamp := range map[string]string{"another build": "v0.1 templates=0011", "no stamp": ""} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			state := dir + "/state"
			if err := os.MkdirAll(state+"/render/agents", 0o700); err != nil {
				t.Fatal(err)
			}
			yml := "home: /home/op\nimage: img:3\nstate_dir: " + state + "\nhosts:\n  h1: {exec: [docker]}\n" +
				"orchestrator: {host: h1, native: true}\nagents:\n  agent-01: {host: h1, token_env: T1}\n"
			_ = os.WriteFile(dir+"/fleet.yaml", []byte(yml), 0o600)
			earlier := time.Now().Add(-time.Minute)
			_ = os.Chtimes(dir+"/fleet.yaml", earlier, earlier)
			_ = os.WriteFile(state+"/render/compose.h1.yaml", []byte("services: {}\n"), 0o600)
			if stamp != "" {
				_ = os.WriteFile(state+"/render/"+render.StampFile, []byte(stamp+"\n"), 0o600)
			}
			hostYAML = dir + "/fleet.yaml"
			t.Cleanup(func() { hostYAML = "" })
			old := runDocker
			defer func() { runDocker = old }()
			runDocker = func(context.Context, []string) ([]byte, error) { return nil, errors.New("docker must not run") }
			out, err := fleetctl(t, &fakeFleetd{}, "up")
			if err == nil || !strings.Contains(err.Error()+out, "another fleetctl: run fleetctl render") {
				t.Fatalf("up on another fleetctl's render: err %v\n%s", err, out)
			}
		})
	}
}
