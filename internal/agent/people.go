package agent

import (
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
)

// operatorChatSet is the operator's own chats on one channel. An id means
// nothing off its channel: whoever may post to another one can write any id.
type operatorChatSet struct {
	channel string // KARMAX channel id; "" for every channel of the kind
	kind    string // channel type
	chats   map[string]bool
}

// SetOperatorChats sets the operator's own chats on WhatsApp (phone, JID or
// "@lid"), whichever account receives them. It replaces every set before it.
func (a *Agent) SetOperatorChats(chats []string) {
	a.operatorChats = nil
	a.AddOperatorChats("", "whatsapp", chats)
}

// AddOperatorChats adds the operator's own chats on one channel. Messages from
// these are commands; any other chat is somebody the agent acts for.
func (a *Agent) AddOperatorChats(channel, kind string, chats []string) {
	set := operatorChatSet{channel: channel, kind: kind, chats: map[string]bool{}}
	for _, c := range chats {
		if n := comms.ChatKey(kind, c); n != "" {
			set.chats[n] = true
		}
	}
	if len(set.chats) > 0 {
		a.operatorChats = append(a.operatorChats, set)
	}
}

// IsOperatorChat reports whether a chat on a channel is one of the operator's
// own: where a message went. Who wrote one is FromOperator. channel may be
// empty when only the kind is known. With no chat configured, none is.
func (a *Agent) IsOperatorChat(channel, kind, chat string) bool {
	if kind == "phone" {
		kind = "whatsapp" // the same numbers
	}
	for _, set := range a.operatorChats {
		here := set.kind == kind
		if set.channel != "" && channel != "" {
			here = set.channel == channel
		}
		if here && set.chats[comms.ChatKey(set.kind, chat)] {
			return true
		}
	}
	return false
}

// InOperatorChat is IsOperatorChat for the chat an event names.
func (a *Agent) InOperatorChat(evt bus.Event) bool {
	str := func(k string) string { v, _ := evt.Payload[k].(string); return v }
	if a.circles() && !directChat(evt) {
		return false // with KARMAX_PEOPLE on a group is a group, listed or not
	}
	return a.IsOperatorChat(str("karmax_channel_id"), str("channel_type"), str("channel_id"))
}

// directChat reports whether an event's chat is known to be with one person.
func directChat(evt bus.Event) bool {
	str := func(k string) string { v, _ := evt.Payload[k].(string); return v }
	return str("audience") == "dm" || comms.PrivateChat(str("channel_type"), str("channel_id"))
}

// SetPeople installs the directory that decides who a message is from by its
// sender. Nil, or a directory that is not on, leaves that to the chat.
func (a *Agent) SetPeople(p *identity.People) { a.people = p }

// FromOperator reports whether the operator sent an event. Anything that
// follows from who is speaking asks this, never the chat.
func (a *Agent) FromOperator(evt bus.Event) bool {
	return identity.FromOperator(evt, a.InOperatorChat(evt), a.people)
}
