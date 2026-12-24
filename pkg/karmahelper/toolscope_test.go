package karmahelper

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
)

type mailTool struct{ ran *int }

func (mailTool) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: "gmail.read"} }

func (m mailTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	*m.ran++
	return tools.SuccessResult("three mails"), nil
}

// An engine inside KARMAX runs its tools without the API, under the same rule.
func TestAnEngineRefusesAColleagueTheOperatorsMail(t *testing.T) {
	toolscope.Set(toolscope.Rules{People: true})
	t.Cleanup(func() { toolscope.Set(toolscope.Rules{}) })
	ran := 0
	for _, c := range []struct {
		from memory.Source
		want int
	}{{memory.Internal("app"), 1}, {memory.ChatSource("whatsapp", "", "dana@example", "dana", "m1", time.Now()), 1}, {memory.Source{}, 2}} {
		out, err := execTool(memory.WithSource(context.Background(), c.from), mailTool{&ran}, nil, nil, nil)
		refused := strings.Contains(out, "operator's own data") || err != nil && strings.Contains(err.Error(), "operator's own data")
		if ran != c.want || refused != (c.from.Chat != "") {
			t.Errorf("%+v: ran %d times, want %d: %q %v", c.from, ran, c.want, out, err)
		}
	}
}
