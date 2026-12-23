package runtime

import (
	"strings"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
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

// judgeOperator says whether a chat message is the operator's, given the
// answer its chat gives (agent.SetOperatorJudge).
func (rt *KarmaxRuntime) judgeOperator(evt bus.Event, today bool) bool {
	if evt.Kind != bus.EventCommsMessage {
		return today
	}
	from, _ := identity.SenderFromEvent(evt)
	return rt.people.FromOperator(from, today)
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
		chat, _ := evt.Payload["channel_id"].(string)
		rt.people.NoteDifference(from, a.IsOperatorChat(chat))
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
