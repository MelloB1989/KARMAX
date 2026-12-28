package runtime

import (
	"maps"
	"os"
	"slices"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// harnessMCPConfig is harness.mcp_servers as the --mcp-config every session
// is limited to, or "" — the CLI's own servers — when unset or unusable. With
// KARMAX_MEMORY_SCOPES=on KARMAX's own memory server is one of them, in the
// place of harness.memory_server if that names one; with count only in its
// place, and with it to fall back on.
func (rt *KarmaxRuntime) harnessMCPConfig() string {
	h := rt.cfg.Harness
	servers := maps.Clone(h.MCPServers)
	if name, server := rt.memoryServer(); server != nil {
		if servers == nil {
			servers = map[string]map[string]any{}
		}
		if _, taken := servers[name]; taken && name != h.MemoryServer {
			rt.log.Warn("harness: the server of this name in mcp_servers is not used: it is KARMAX's own", zap.String("name", name))
		}
		servers[name] = server
	}
	h.MCPServers = servers
	cfg, err := h.MCPConfigJSON()
	if err != nil {
		rt.log.Warn("harness: ignoring mcp_servers", zap.Error(err))
		return ""
	}
	return cfg
}

// standsInFor is the server of mcp_servers that KARMAX's own memory server takes
// the place of, "" for none.
func (rt *KarmaxRuntime) standsInFor() string {
	h := rt.cfg.Harness
	theirs, named := h.MCPServers[h.MemoryServer]
	if !named || rt.apiBaseURL == "" {
		return ""
	}
	switch rt.scopes() {
	case memory.ScopesOn:
		return h.MemoryServer
	case memory.ScopesCount:
		if _, ok := circle.RawServerOf(theirs); ok {
			return h.MemoryServer
		}
	}
	return ""
}

// memoryServer is KARMAX's memory server and its name, nil when sessions get none.
func (rt *KarmaxRuntime) memoryServer() (string, map[string]any) {
	h, bin := rt.cfg.Harness, hostpaths.KarmaxBin()
	theirs, named := h.MCPServers[h.MemoryServer]
	if h.MemoryServer != "" && !named {
		rt.log.Warn("harness: memory_server names no server of mcp_servers", zap.String("name", h.MemoryServer))
	}
	if rt.apiBaseURL == "" {
		return "", nil
	}
	switch rt.scopes() {
	case memory.ScopesOn:
		if named {
			return h.MemoryServer, circle.MemoryMCPServer(bin, rt.apiBaseURL, nil)
		}
		if h.MemoryServer == "" && len(h.MCPServers) > 0 {
			rt.log.Warn("harness: sessions keep every server of mcp_servers beside KARMAX's memory server; one that reads KARMAX's memory store by itself tells anybody everything in it. Name that one in memory_server, and KARMAX's takes its place",
				zap.Strings("mcp_servers", slices.Sorted(maps.Keys(h.MCPServers))))
		}
		return circle.ServerName, circle.MemoryMCPServer(bin, rt.apiBaseURL, nil)
	case memory.ScopesCount:
		if raw, ok := circle.RawServerOf(theirs); named && ok {
			return h.MemoryServer, circle.MemoryMCPServer(bin, rt.apiBaseURL, &raw)
		} else if named {
			rt.log.Warn("harness: memory_server is not started as a command, so what sessions read through it is not counted", zap.String("name", h.MemoryServer))
		}
	}
	return "", nil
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
	body: "No chat is known as yours, or nothing proves that a message in it is yours, so the rule would keep your own memory from you too. Memory is read as before. " +
		"Set your chat (WHATSAPP_OPERATOR_CHATS with WHATSAPP_WEBHOOK_SECRET, or operator_chats in a channel's settings) or KARMAX_PEOPLE=on with an operator, and restart."}

// provesOperator reports a channel whose messages can be the operator's: those of
// WhatsApp only are when the bridge signs them, and those of a webhook when it has
// a token (operatorNotices).
func provesOperator(c operatorChannel) bool {
	return !c.open && (c.kind != "whatsapp" || os.Getenv("WHATSAPP_WEBHOOK_SECRET") != "")
}

// holdScopes leaves KARMAX_MEMORY_SCOPES=on out of force while no operator is
// known: everybody would be told as little as a stranger. It reports whether it did.
func holdScopes(f *memory.ManagerFactory, chats []operatorChannel, people *identity.People, log *zap.Logger) bool {
	if f.Scopes() != memory.ScopesOn || people.Mode() == identity.ModeOn || slices.ContainsFunc(chats, provesOperator) {
		return false
	}
	f.UseScopes(memory.ScopesOff)
	log.Error(noOperatorForScopes.title, zap.String("why", noOperatorForScopes.body))
	return true
}

// operatorGone is told when the last operator was taken out while KARMAX runs.
var operatorGone = setupNotice{key: "memory-scopes:operator-gone", title: "Nobody is set as the operator any more",
	body: "KARMAX_PEOPLE=on and the last operator was taken out, so KARMAX takes nobody's messages as yours and tells nobody all of memory. " +
		"Set one with `karmax people set-operator <channel> <your id there>`. Until then the rule stays in force: it is not lifted by itself, as everybody would then be told everything."}

// checkOperatorSet tells once when no operator is left, and forgets it when one
// is set again.
func (rt *KarmaxRuntime) checkOperatorSet() {
	if rt.store == nil || rt.people.Mode() != identity.ModeOn {
		return
	}
	switch set, err := rt.people.OperatorSet(); {
	case err != nil:
		rt.log.Warn("people: could not look for an operator", zap.Error(err))
	case set:
		_ = rt.store.KVDelete(setupGroup, operatorGone.key)
	default:
		if _, told, err := rt.store.KVGet(setupGroup, operatorGone.key); err == nil && !told {
			rt.log.Error(operatorGone.title, zap.String("why", operatorGone.body))
		}
		tellSetup(rt.store, rt.loopDefaultAgent, operatorGone)
	}
}
