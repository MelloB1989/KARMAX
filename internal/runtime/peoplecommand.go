package runtime

import (
	"errors"
	"regexp"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// Whose a proposed handle is, is decided by a command read here, never by a
// model: a confirmed handle speaks with its person's rights. The command is the
// whole message, so a quoted or forwarded line inside another text is none.
var rePeopleCommand = regexp.MustCompile(`(?i)^(confirm|reject)\s+([0-9a-f]{12})[.!]?$`)

// peopleCommand carries out "confirm <key>" or "reject <key>", as said by the
// operator. The caller has established that they said it.
func (rt *KarmaxRuntime) peopleCommand(text string) (reply string, handled bool) {
	m := rePeopleCommand.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil || rt.store == nil {
		return "", false
	}
	key := strings.ToLower(m[2])
	if strings.EqualFold(m[1], "reject") {
		if err := rt.store.RejectPeopleProposal(key); err != nil {
			return rt.peopleCommandFailed(key, err), true
		}
		return "Noted: it is not theirs, and you will not be asked again.", true
	}
	p, err := rt.store.ConfirmPeopleProposal(key, "operator")
	if err != nil {
		return rt.peopleCommandFailed(key, err), true
	}
	whose := p.PersonID
	if who, ok, err := rt.store.GetPerson(p.PersonID); err == nil && ok {
		whose = strings.TrimSpace(who.Name + " (" + who.Role + ", " + who.ID + ")")
	}
	reply = p.Channel + " " + p.ID + " now belongs to " + whose + "."
	// Said here and in the app, so that a confirmation nobody meant is seen.
	builtin.PushAppNotificationQuiet(rt.store, rt.loopDefaultAgent, setupKind, "Who is who changed", reply)
	return reply, true
}

func (rt *KarmaxRuntime) peopleCommandFailed(key string, err error) string {
	switch {
	case errors.Is(err, store.ErrNoProposal):
		return "There is no open proposal " + key + ". `karmax people proposals` lists them."
	case errors.Is(err, store.ErrHandleTaken):
		return "Not done: that id already belongs to somebody else. Unlink it first."
	}
	rt.log.Error("people: could not decide a proposal", zap.String("key", key), zap.Error(err))
	return "Not done: the directory of people could not be written."
}

// peopleCommandMessage carries out a people command that came as a message. It
// takes one only from the operator's own proven account, in a direct chat:
// a chat listed as theirs is not enough, for others may write there.
func (rt *KarmaxRuntime) peopleCommandMessage(evt bus.Event) bool {
	if evt.Kind != bus.EventCommsMessage || rt.people.Mode() == identity.ModeOff {
		return false
	}
	text, _ := evt.Payload["content"].(string)
	if !rePeopleCommand.MatchString(strings.TrimSpace(text)) {
		return false
	}
	from, ok := identity.SenderFromEvent(evt)
	if !ok || from.Unverified || from.Audience != comms.AudienceDM || !rt.people.IsOperator(from) {
		return false
	}
	channel, _ := evt.Payload["karmax_channel_id"].(string)
	chat, _ := evt.Payload["channel_id"].(string)
	if _, err := rt.deliverWith(store.Delivery{Key: "people-command:" + evt.ID, ChannelID: channel, Target: chat}, func() error {
		reply, _ := rt.peopleCommand(text)
		return rt.sendFrom(comms.ProducerStatus, channel, chat, reply)
	}); err != nil {
		rt.log.Warn("people: could not answer a command", zap.Error(err))
	}
	return true
}
