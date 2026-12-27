package server

import (
	"context"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// What a session answers with (fleetapi.ChatSettings), as the list and the
// stream give it. Switching is not here.

// chatSetter is a desk that knows what a session's Claude Code runs with; May is not its to say.
type chatSetter interface {
	Settings(ctx context.Context, user, claude string) (fleetapi.ChatSettings, error)
}

// agentSetter is agentchat's Manager, once it knows a chat's settings.
type agentSetter interface {
	Settings(chat string) (now fleetapi.ChatSettings, ok bool)
}

// maySet is what c may switch a session of the desk to, nil for nothing.
func (c chatRights) maySet(s fleetapi.DeskSession) *fleetapi.ChatMay { return nil }

// maySet is what c may switch a chat with an agent to, nil for nothing.
func (a agentChats) maySet(c *Caller, m *agentchat.Manager, x agentchat.Chat) *fleetapi.ChatMay {
	if m.MaySet == nil || !strings.EqualFold(x.Owner, c.Login) {
		return nil
	}
	return m.MaySet(x, m.Known(x)) // as each turn asks: what is offered is what runs
}
