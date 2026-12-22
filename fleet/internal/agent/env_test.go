package agent

import (
	"os"
	"strings"
	"testing"
)

// Children inherit this process's env, so it keeps none of the host's tokens, keys or FLEET_* variables.
func TestMain(m *testing.M) {
	keep := map[string]string{}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "TERM", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			keep[k] = v
		}
	}
	os.Clearenv()
	for k, v := range keep {
		os.Setenv(k, v)
	}
	// An agent image ships plugins that a host running these tests lacks.
	os.Setenv("FLEET_PLUGINS_DIR", "/nonexistent")
	os.Exit(m.Run())
}

func TestEnvIsMinimal(t *testing.T) {
	t.Parallel()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "PATH", "HOME", "TMPDIR", "TERM", "LANG", "FLEET_PLUGINS_DIR":
		default:
			t.Errorf("test env inherited %s", k)
		}
	}
}
