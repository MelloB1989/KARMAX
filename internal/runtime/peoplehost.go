package runtime

import (
	"strings"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// newPeople builds the directory of people from KARMAX_PEOPLE. An error means
// KARMAX must not start: the setting is unreadable, or it is on and nobody is
// the operator.
func newPeople(getenv func(string) string, who *identity.Directory, s *store.Store, log *zap.Logger) (*identity.People, error) {
	mode, err := identity.ParseMode(getenv("KARMAX_PEOPLE"))
	if err != nil {
		return nil, err
	}
	return identity.NewPeople(mode, who, s, log)
}

// fromOperator reports whether the operator sent an event. The agent answers,
// being what knows the operator's chats; with no agent, none is known.
func (rt *KarmaxRuntime) fromOperator(evt bus.Event) bool {
	if a, ok := rt.agents.Get(evt.AgentID); ok && a != nil {
		return a.FromOperator(evt)
	}
	return identity.FromOperator(evt, false, rt.people)
}

// operatorChannel is the operator's own chats on one channel.
type operatorChannel struct {
	channel, kind string
	chats         []string
}

// operatorChatsByChannel says which chats are the operator's on which channel:
// WHATSAPP_OPERATOR_CHATS on every WhatsApp account, and on any other channel
// its own operator_chats setting (comma-separated ids).
func operatorChatsByChannel(channels []config.ChannelConfig, whatsApp []string) []operatorChannel {
	var out []operatorChannel
	for _, ch := range channels {
		kind := strings.ToLower(strings.TrimSpace(ch.Type))
		chats := splitCSV(ch.Settings["operator_chats"])
		if kind == "whatsapp" {
			chats = whatsApp
		}
		if len(chats) > 0 {
			out = append(out, operatorChannel{channel: ch.ID, kind: kind, chats: chats})
		}
	}
	return out
}

// notePerson learns from who sent an event and, in shadow, logs when judging a
// chat message by its sender would have changed the answer.
func (rt *KarmaxRuntime) notePerson(a *agent.Agent, evt bus.Event) {
	if rt.people.Mode() == identity.ModeOff {
		return
	}
	from, ok := identity.SenderFromEvent(evt)
	if !ok {
		return
	}
	if err := rt.people.Observe(from); err != nil {
		rt.log.Warn("people: could not learn from a sender", zap.String("event", evt.ID), zap.Error(err))
	}
	if evt.Kind == bus.EventCommsMessage {
		rt.people.NoteDifference(from, a.FromOperator(evt))
	}
}

// operatorChatOf is where what is meant for the operator goes: the preferred
// chat when it is one of theirs, else the first that is, else nowhere ("").
func operatorChatOf(operatorChats []string, preferred string) string {
	for _, c := range operatorChats {
		if n := normalizeChat(c); n != "" && n == normalizeChat(preferred) {
			return preferred
		}
	}
	for _, c := range operatorChats {
		if c = strings.TrimSpace(c); c != "" {
			return c
		}
	}
	return ""
}

// operatorSender sends to the operator's chat on WhatsApp; nil when there is
// no such channel or chat.
func operatorSender(mgr *comms.Manager, producer, chat string) func(string) error {
	id, _ := mgr.FindChannelIDByType("whatsapp")
	if id == "" || chat == "" {
		return nil
	}
	return func(text string) error { return mgr.SendFrom(producer, id, chat, text) }
}
