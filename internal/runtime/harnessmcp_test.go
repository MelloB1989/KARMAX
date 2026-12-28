package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// Only a rule in force brings KARMAX's own memory server, and no token is in
// what anybody may read of a process.
func TestSessionsGetKarmaxsMemoryServerWithTheRule(t *testing.T) {
	rt := sessionRuntime(t)
	rt.cfg.Harness.MCPServers = map[string]map[string]any{"notes": {"command": "x"}, circle.ServerName: {"command": "theirs"}}
	servers := func() map[string]any {
		var got struct{ McpServers map[string]any }
		if err := json.Unmarshal([]byte(rt.harnessMCPConfig()), &got); err != nil {
			t.Fatal(err)
		}
		return got.McpServers
	}
	for _, s := range []memory.Scoping{memory.ScopesOff, memory.ScopesCount, memory.ScopesShadow} {
		rt.memory.UseScopes(s)
		if raw := rt.harnessMCPConfig(); strings.Contains(raw, "--memory") || len(servers()) != 2 {
			t.Errorf("scopes %v: %s", s, raw)
		}
	}
	rt.memory.UseScopes(memory.ScopesOn)
	raw := rt.harnessMCPConfig()
	if !strings.Contains(raw, "--memory") || strings.Contains(raw, "theirs") || len(servers()) != 2 {
		t.Errorf("on: %s", raw)
	}
	for _, secret := range []string{madeUpFull, madeUpSession, madeUpWorker} {
		if strings.Contains(raw, secret) {
			t.Error("a token is on the command line")
		}
	}
}

func TestScopesAreNotInForceWithoutAnOperator(t *testing.T) {
	for _, c := range []struct {
		scopes memory.Scoping
		chats  []operatorChannel
		want   memory.Scoping
	}{
		{memory.ScopesOn, nil, memory.ScopesOff}, {memory.ScopesOn, []operatorChannel{{channel: "wa"}}, memory.ScopesOn},
		{memory.ScopesOn, []operatorChannel{{channel: "hook", kind: "webhook", open: true}}, memory.ScopesOff},
		{memory.ScopesOn, []operatorChannel{{channel: "hook", kind: "webhook", open: true}, {channel: "slack", kind: "slack"}}, memory.ScopesOn},
		{memory.ScopesCount, nil, memory.ScopesCount}, {memory.ScopesShadow, nil, memory.ScopesShadow}, {memory.ScopesOff, nil, memory.ScopesOff},
	} {
		rt := sessionRuntime(t)
		rt.memory.UseScopes(c.scopes)
		held := holdScopes(rt.memory, c.chats, rt.people, zap.NewNop())
		if got := rt.memory.Scopes(); got != c.want || held != (c.scopes != c.want) {
			t.Errorf("%v with %d chats: %v, held %v", c.scopes, len(c.chats), got, held)
		}
	}
}

// KARMAX's server stands in the place of the one that reads the store by itself,
// under its name, so that what names its tools goes on working.
func TestKarmaxsMemoryServerTakesThePlaceOfTheRawOne(t *testing.T) {
	for _, c := range []struct {
		name          string
		scopes        memory.Scoping
		raw           map[string]any
		ours, falling bool
	}{
		{"off", memory.ScopesOff, map[string]any{"command": "theirs"}, false, false},
		{"shadow", memory.ScopesShadow, map[string]any{"command": "theirs"}, false, false},
		{"count", memory.ScopesCount, map[string]any{"command": "theirs"}, true, true},
		{"count, a server that is no command", memory.ScopesCount, map[string]any{"type": "http", "url": "http://127.0.0.1:1"}, false, false},
		{"on", memory.ScopesOn, map[string]any{"command": "theirs"}, true, false},
	} {
		rt := sessionRuntime(t)
		rt.cfg.Harness.MCPServers = map[string]map[string]any{"store": c.raw, "notes": {"command": "x"}}
		rt.cfg.Harness.MemoryServer = "store"
		rt.memory.UseScopes(c.scopes)
		var got struct{ McpServers map[string]map[string]any }
		if err := json.Unmarshal([]byte(rt.harnessMCPConfig()), &got); err != nil {
			t.Fatal(err)
		}
		is, _ := json.Marshal(got.McpServers["store"])
		if ours := strings.Contains(string(is), "--memory"); len(got.McpServers) != 2 || ours != c.ours || strings.Contains(string(is), "--fallback") != c.falling {
			t.Errorf("%s: %v", c.name, got.McpServers)
		}
		if rt.cfg.Harness.MCPServers["store"]["command"] != c.raw["command"] {
			t.Errorf("%s: the config itself is changed", c.name)
		}
	}
}
