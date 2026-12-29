package agentchat

import (
	"context"
	"io"
	"strings"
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

type briefHost struct {
	Host
	got string
}

func (h *briefHost) Prepare(_ context.Context, _ string, _ int, files io.Reader) error {
	b, err := io.ReadAll(files)
	h.got = string(b)
	return err
}

func TestADevpodsBriefSaysHowToAsk(t *testing.T) {
	h := &briefHost{}
	if err := (&Manager{}).prepare(context.Background(), h, Turn{Files: "sum"}, custom.Profile{Devpod: true}, "Be kind."); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Be kind.", "/home/dev/work/RESTORE.md", "mcp__fleet__ask"} {
		if !strings.Contains(h.got, want) {
			t.Errorf("the brief lacks %q", want)
		}
	}
}
