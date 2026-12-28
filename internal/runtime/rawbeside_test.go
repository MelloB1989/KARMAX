package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// With the rule on, a server beside KARMAX's own may read the whole store: that
// is said unless one of them is named as the one KARMAX's stands in for.
func TestARawServerBesideKarmaxsIsSaid(t *testing.T) {
	for named, warns := range map[string]int{"": 1, "store": 0} {
		rt := sessionRuntime(t)
		core, logs := observer.New(zap.WarnLevel)
		rt.log = zap.New(core)
		rt.cfg.Harness.MCPServers = map[string]map[string]any{"store": {"command": "raw"}}
		rt.cfg.Harness.MemoryServer = named
		rt.memory.UseScopes(memory.ScopesOn)
		if _ = rt.harnessMCPConfig(); logs.Len() != warns {
			t.Errorf("memory_server %q: %d warnings, want %d", named, logs.Len(), warns)
		}
	}
}
