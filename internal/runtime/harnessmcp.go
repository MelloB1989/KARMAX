package runtime

import (
	"encoding/json"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// harnessMCPConfig is harness.mcp_servers as the --mcp-config every session
// is limited to, or "" — the CLI's own servers — when unset or unusable. With
// KARMAX_MEMORY_SCOPES=on KARMAX's own memory server is one of them.
func (rt *KarmaxRuntime) harnessMCPConfig() string {
	h := rt.cfg.Harness
	if rt.scopes() == memory.ScopesOn && rt.apiBaseURL != "" {
		servers := map[string]any{circle.ServerName: circle.MemoryMCPServer(hostpaths.KarmaxBin(), rt.apiBaseURL)}
		for name, server := range h.MCPServers {
			if _, taken := servers[name]; taken {
				rt.log.Warn("harness: the server of this name in mcp_servers is not used: it is KARMAX's own", zap.String("name", name))
				continue
			}
			servers[name] = server
		}
		b, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err == nil {
			return string(b)
		}
		rt.log.Warn("harness: ignoring mcp_servers", zap.Error(err))
		return ""
	}
	cfg, err := h.MCPConfigJSON()
	if err != nil {
		rt.log.Warn("harness: ignoring mcp_servers", zap.Error(err))
		return ""
	}
	return cfg
}

// scopes is how the rule of memory holds in this process.
func (rt *KarmaxRuntime) scopes() memory.Scoping {
	if rt.memory == nil {
		return memory.ScopesOff
	}
	return rt.memory.Scopes()
}

// sessionNotes is where one run of a session notes what its turn was shown of
// memory, nil between turns.
func (rt *KarmaxRuntime) sessionNotes(run string) *memory.Turn {
	if rt.harness == nil {
		return nil
	}
	if ctx := rt.harness.TurnContext(run); ctx != nil {
		return memory.TurnFrom(ctx)
	}
	return nil
}

// noOperatorForScopes is told when KARMAX_MEMORY_SCOPES=on would cut everybody.
var noOperatorForScopes = setupNotice{key: "memory-scopes:no-operator", title: "KARMAX_MEMORY_SCOPES=on is not in force",
	body: "No chat is known as yours, so the rule would keep your own memory from you too. Memory is read as before. " +
		"Set your chat (WHATSAPP_OPERATOR_CHATS, or operator_chats in a channel's settings) or KARMAX_PEOPLE=on with an operator, and restart."}

// holdScopes leaves KARMAX_MEMORY_SCOPES=on out of force while no operator is
// known: everybody would be told as little as a stranger. It reports whether it did.
func holdScopes(f *memory.ManagerFactory, chats []operatorChannel, people *identity.People, log *zap.Logger) bool {
	if f.Scopes() != memory.ScopesOn || len(chats) > 0 || people.Mode() == identity.ModeOn {
		return false
	}
	f.UseScopes(memory.ScopesOff)
	log.Error(noOperatorForScopes.title, zap.String("why", noOperatorForScopes.body))
	return true
}
