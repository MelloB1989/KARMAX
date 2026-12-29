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
		"a memory by its id":  {"memory.forget", map[string]any{"id": "m1"}, false}, // memory.MayTakeAway decides,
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

// An account is the chat's own or a shared one; a message as the operator needs
// a shared one by name, since without a name it is the operator's default.
func TestOthersNameNoAccountOfTheOperators(t *testing.T) {
	Set(Rules{People: true, Memory: true, Config: Config{SharedAccounts: []string{"office@example.com"}}})
	t.Cleanup(func() { Set(Rules{}) })
	theirs := memory.WithSource(t.Context(), memory.ChatSource("gchat", "bot@example.com", "spaces/A", "U1", "m", time.Now()))
	for _, c := range []struct {
		tool, account string
		refused       bool
	}{
		{"gchat.send", "", true},
		{"gchat.send", "bot@example.com", true},
		{"gchat.send", "Office@example.com", false},
		{"gchat.messages", "", false},
		{"gchat.messages", "bot@example.com", false},
		{"gchat.messages", "office@example.com", false},
		{"gchat.messages", "me@example.com", true},
		{"gchat.messages@me@example.com", "", true},
	} {
		in := map[string]any{"space": "spaces/A"}
		if c.account != "" {
			in["account"] = c.account
		}
		if why := RefuseCall(theirs, false, c.tool, in); (why != "") != c.refused {
			t.Errorf("%s as %q: %q", c.tool, c.account, why)
		}
	}
}

// A message asked for again says so in its input; the send guard decides it.
func TestOthersMayAskForAMessageAgain(t *testing.T) {
	Set(Rules{People: true, Memory: true})
	t.Cleanup(func() { Set(Rules{}) })
	theirs := memory.WithSource(t.Context(), memory.ChatSource("whatsapp", "wa", "C1", "U1", "m", time.Now()))
	if why := RefuseCall(theirs, false, "comms.send", map[string]any{"target": "C1", "content": "x", "repeat": true, "repeat_reason": "they asked"}); why != "" {
		t.Error(why)
	}
}
