package agentchat

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

func TestADevpodHasNoToolsOfFleetds(t *testing.T) {
	m := &Manager{Memory: struct{ Memory }{}}
	if p := m.withRecall(custom.Profile{Devpod: true}); len(p.Commands) != 0 || len(namesOf(p)) != 0 {
		t.Errorf("a devpod's turn is promised %v", namesOf(p))
	}
	if p := m.withRecall(custom.Profile{}); len(p.Commands) == 0 {
		t.Error("another chat's has none")
	}
}
