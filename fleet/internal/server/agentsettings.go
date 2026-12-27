package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// ChatMaySet is what a chat's owner may switch it to, by the entries that give them its profile.
func (g *Groups) ChatMaySet(x agentchat.Chat, known []claudemodels.Model) *fleetapi.ChatMay {
	return mayOf(g.chatRules(x), known)
}

// setSettings is POST …/settings of a chat with an agent: another model or effort from its next turn on.
func (a agentChats) setSettings(w http.ResponseWriter, r *http.Request, m *agentchat.Manager, x agentchat.Chat) (any, error) {
	leave, err := agentWrites.enter(callerOf(r).Login, "writes")
	if err != nil {
		return nil, err
	}
	defer leave()
	var in fleetapi.ChatSet
	if err := chatBody(w, r, &in); err != nil {
		return nil, err
	}
	c, err := a.now(r) // the body took its time
	if err != nil {
		return nil, err
	}
	switch {
	case !a.may(c, m, x):
		return nil, noChat(x.ID)
	case !strings.EqualFold(x.Owner, c.Login):
		return nil, forbidden{errors.New("only its owner switches a chat's model or effort")}
	case m.MaySet == nil:
		return nil, forbidden{errors.New("no model can be switched here")}
	}
	known := m.Known(x) // once: they may arrive between two looks
	may := m.MaySet(x, known)
	if may == nil && len(known) > 0 {
		return nil, forbidden{errors.New("your groups do not let you switch this chat's model or effort")}
	}
	if err := m.Switch(x.ID, in, may); err != nil {
		return nil, err
	}
	now, _ := m.Settings(x.ID)
	now.May = may
	if now.Model != nil {
		chatLog("chat: %q switched %s to %s %s", c.Login, x.ID, now.Model.ID, now.Effort)
	}
	return now, nil
}
