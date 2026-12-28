package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
)

func TestTheJudgeOutsideKarmaxNeedsTheAPI(t *testing.T) {
	keyed := envOf(map[string]string{memoryAnthropicKeyEnv: "k"})
	on := func(provider string) *config.KarmaxConfig {
		return &config.KarmaxConfig{Agents: []config.AgentDefConfig{{ExtractModel: config.AgentModelConfig{Provider: provider, Model: "claude-test"}}}}
	}
	if j, err := MemoryRoutingJudge(on("anthropic"), keyed); err != nil || j == nil {
		t.Errorf("configured: %v", err)
	}
	for name, c := range map[string]struct {
		cfg *config.KarmaxConfig
		env map[string]string
	}{
		"no agent": {&config.KarmaxConfig{}, map[string]string{memoryAnthropicKeyEnv: "k"}},
		"harness":  {on(""), map[string]string{memoryAnthropicKeyEnv: "k"}},
		"no key":   {on("anthropic"), nil},
	} {
		if j, err := MemoryRoutingJudge(c.cfg, envOf(c.env)); err == nil || j != nil {
			t.Errorf("%s: a judge", name)
		}
	}
}
