package agentchat

import (
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/persona"
)

// withPersona puts the persona before a profile's brief. Claude Code keeps a
// session's first system prompt as it resumes it, so a chat whose session was
// begun with another persona begins a new one, from what was said.
func (m *Manager) withPersona(t *Turn, c Chat, p custom.Profile, brief string) string {
	text := ""
	if m.Persona != nil && (p.Persona == nil || *p.Persona) {
		var err error
		if text, err = m.Persona(); err != nil {
			m.Log("chat %s: it is answered without the persona: %v", c.ID, err)
		}
	}
	if sum := persona.Sum(text); sum != c.Persona {
		t.Prev = ""
		m.turnNow(c, func(x *Chat) []ledger.ChatMessage {
			x.Persona, x.Session, x.Turn.Prev = sum, "", "" // also when this turn fails
			return nil
		})
	}
	if text == "" {
		return brief
	}
	return text + "\n" + brief
}
