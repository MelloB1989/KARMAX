package agent

import (
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/identity"
)

// SetPeople installs the directory that decides who a message is from by its
// sender. Nil, or a directory that is not on, leaves that to the chat.
func (a *Agent) SetPeople(p *identity.People) { a.people = p }

// FromOperator reports whether the operator sent an event. Anything that
// follows from who is speaking asks this, never the chat.
func (a *Agent) FromOperator(evt bus.Event) bool {
	chat, _ := evt.Payload["channel_id"].(string)
	return identity.FromOperator(evt, a.isFromOperator(chat), a.people)
}
