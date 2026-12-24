package toolscope

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

func TestAnArgumentThatIsNotTheirsIsRefusedToOthers(t *testing.T) {
	Set(Rules{People: true, Memory: true})
	t.Cleanup(func() { Set(Rules{}) })
	schema := func(props, required string) json.RawMessage {
		return json.RawMessage(`{"type":"object","properties":{` + props + `},"required":[` + required + `]}`)
	}
	for name, c := range map[string]struct {
		m    tools.ToolManifest
		want bool
	}{
		"declared":             {tools.ToolManifest{Name: "tools.search", Parameters: schema(`"query":{}`, `"query"`)}, true},
		"a new argument":       {tools.ToolManifest{Name: "tools.search", Parameters: schema(`"query":{},"url":{}`, ``)}, false},
		"needs a file":         {tools.ToolManifest{Name: "whatsapp.send_media", Parameters: schema(`"to":{},"path":{}`, `"path"`)}, false},
		"may name what is not": {tools.ToolManifest{Name: "propose", Parameters: schema(`"title":{},"withdraw":{}`, `"title"`)}, true},
	} {
		c.m.StartsNothing = true
		if got := OfferedTool(c.m); got != c.want {
			t.Errorf("%s: offered %v", name, got)
		}
	}
	theirs := memory.WithSource(t.Context(), memory.ChatSource("slack", "main", "D1", "U1", "m", time.Now()))
	mine := memory.WithSource(t.Context(), memory.Source{Operator: true})
	for name, c := range map[string]struct {
		tool    string
		in      map[string]any
		refused bool
	}{
		"themselves":          {"slack.user", map[string]any{"user": "U1"}, false},
		"somebody else":       {"slack.user", map[string]any{"user": "U2"}, true},
		"an approval":         {"propose", map[string]any{"title": "x", "withdraw": "p1"}, true},
		"a proposal":          {"propose", map[string]any{"title": "x"}, false},
		"a memory by its id":  {"memory.forget", map[string]any{"id": "m1"}, true},
		"a file":              {"whatsapp.send_media", map[string]any{"to": "D1", "path": "/x"}, true},
		"an unknown argument": {"comms.send", map[string]any{"content": "x", "file": "/x"}, true},
	} {
		if got := RefuseCall(theirs, false, c.tool, c.in) != ""; got != c.refused {
			t.Errorf("%s: refused %v", name, got)
		}
		if why := RefuseCall(mine, false, c.tool, c.in); why != "" {
			t.Errorf("%s: the operator is refused: %s", name, why)
		}
	}
	Set(Rules{})
	if !OfferedTool(tools.ToolManifest{Name: "whatsapp.send_media", StartsNothing: true}) || RefuseCall(theirs, false, "slack.user", map[string]any{"user": "U2"}) != "" {
		t.Error("something is kept back with people off")
	}
}
