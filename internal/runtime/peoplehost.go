package runtime

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// newPeople builds the directory of people from KARMAX_PEOPLE
// (internal/switches): a value it does not know is off, and said. An error
// means KARMAX must not start: it is on and nobody is the operator.
func newPeople(getenv func(string) string, who *identity.Directory, s *store.Store, log *zap.Logger) (*identity.People, error) {
	env := switches.Env(getenv)
	if w := env.Warning("KARMAX_PEOPLE"); w != "" {
		log.Warn(w)
	}
	mode, err := identity.ParseMode(env.Level("KARMAX_PEOPLE"))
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
	// open is a webhook channel without a token: anybody could write there, so
	// nothing in it is taken for the operator's (operatorNotices).
	open bool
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
			out = append(out, operatorChannel{channel: ch.ID, kind: kind, chats: chats, open: kind == "webhook" && ch.Settings["inbound_token"] == ""})
		}
	}
	return out
}

// notePerson learns from who sent an event and, in shadow, logs when judging a
// chat message by its sender would have changed the answer.
func (rt *KarmaxRuntime) notePerson(a *agent.Agent, evt bus.Event) {
	from, ok := identity.SenderFromEvent(evt)
	if !ok {
		return
	}
	rt.noteWhatsApp(evt, from)
	if rt.people.Mode() == identity.ModeOff {
		return
	}
	if err := rt.people.Observe(from); err != nil {
		rt.log.Warn("people: could not learn from a sender", zap.String("event", evt.ID), zap.Error(err))
	}
	if evt.Kind == bus.EventCommsMessage {
		rt.people.NoteDifference(from, a.FromOperator(evt))
	}
}

// operatorChatOf is where what is meant for the operator alone goes on
// WhatsApp: the preferred chat when it is one of theirs, else the first that
// is, else nowhere (""). Only a chat known to be private is chosen: a group may
// be listed among the operator's chats, and others read it.
func operatorChatOf(operatorChats []string, preferred string) string {
	if chats := privateChats("whatsapp", operatorChats, preferred); len(chats) > 0 {
		return chats[0]
	}
	return ""
}

// privateChats are those of the operator's chats known to be private, the
// preferred one first when it is among them.
func privateChats(kind string, chats []string, preferred string) []string {
	var out []string
	for _, c := range chats {
		if c = strings.TrimSpace(c); !comms.PrivateChat(kind, c) {
			continue
		}
		if comms.ChatKey(kind, c) == comms.ChatKey(kind, preferred) && comms.PrivateChat(kind, preferred) {
			out = append([]string{strings.TrimSpace(preferred)}, out...)
			continue
		}
		out = append(out, c)
	}
	return out
}

// setupNotice is something about how the operator is set that they must know,
// told in the app once each time it comes up, and listed by `karmax doctor`
// until it is fixed.
type setupNotice struct{ key, title, body string }

// operatorNotices are the channels whose messages are not taken as the
// operator's though the install expects them to be, and a missing private chat.
func operatorNotices(channels []config.ChannelConfig, on []operatorChannel, whatsApp []string, secret string, people *identity.People) []setupNotice {
	mode := people.Mode()
	mine := operatorLinkedOn(channels, people)
	for _, o := range on {
		mine[o.channel] = true
	}
	var out []setupNotice
	for _, ch := range channels {
		nobody := len(on) == 0 && mode != identity.ModeOn // it used to mean everybody
		because, fix, reason := "", "", ""
		switch kind := strings.ToLower(strings.TrimSpace(ch.Type)); {
		case !mine[ch.ID] && !nobody:
			continue
		case kind == "whatsapp" && secret == "":
			reason, because = "unsigned", "nothing signs them, so anybody who can reach the webhook could write as you"
			fix = "set WHATSAPP_WEBHOOK_SECRET in the daemon's environment, and the same value as the wacli webhook's --secret"
			if nobody {
				fix += "; then set WHATSAPP_OPERATOR_CHATS to your own number"
			}
		case kind == "webhook" && ch.Settings["inbound_token"] == "":
			reason, because = "no-token", "the channel has no inbound_token, so anybody who finds its address could write as you"
			fix = "set inbound_token in the channel's settings, and send it with every post"
			if nobody {
				fix += "; then set operator_chats there to your own chat"
			}
		case nobody && kind == "whatsapp":
			reason, because, fix = "no-chat", "no chat is set as yours", "set WHATSAPP_OPERATOR_CHATS to your own number"
		case nobody:
			reason, because, fix = "no-chat", "no chat is set as yours", "set operator_chats in the channel's settings to your own chat with KARMAX"
		default:
			continue
		}
		out = append(out, setupNotice{key: "operator-setup:" + ch.ID + ":" + reason,
			title: "Your messages from " + ch.ID + " are not taken as yours",
			body:  "Messages from " + ch.ID + " are no longer taken as yours, because " + because + ". To fix it: " + fix + ". Then restart KARMAX."})
	}
	if len(whatsApp) > 0 && operatorChatOf(whatsApp, "") == "" {
		out = append(out, setupNotice{key: "operator-setup:no-private-chat", title: "KARMAX has no private WhatsApp chat with you",
			body: "What is meant for you alone is not sent on WhatsApp, because every chat in WHATSAPP_OPERATOR_CHATS is a group or is not a number. " +
				"To fix it: add your own number. Then restart KARMAX."})
	}
	return out
}

// alertsByName says whether a channel's alerts go to the chat its target_chat
// names. WhatsApp's own ids show which chat is private; elsewhere the setting
// is how the operator says so.
func alertsByName(ch config.ChannelConfig) bool {
	switch strings.ToLower(strings.TrimSpace(ch.Type)) {
	case "whatsapp", "":
		return false
	}
	return true
}

// setNamedAlertChats gives comms the chats named for alerts, and returns a
// notice for each channel that now gets none. Before, an alert went to whoever
// wrote there last, so an install may count on it.
func setNamedAlertChats(mgr *comms.Manager, channels []config.ChannelConfig, log *zap.Logger) []setupNotice {
	var out []setupNotice
	for _, ch := range channels {
		if !alertsByName(ch) {
			continue
		}
		chat := strings.TrimSpace(ch.Settings["target_chat"])
		if mgr.SetAlertChat(ch.ID, chat) {
			out = append(out, sharedAlertNotice(ch.ID, chat))
			log.Warn("the chat named for alerts is a group, so it gets none; name a private one in target_chat", zap.String("channel", ch.ID))
			continue
		}
		if chat != "" || dndEnabled(ch.Settings) || slices.ContainsFunc(splitCSV(ch.Settings["operator_chats"]),
			func(c string) bool { return comms.PrivateChat(ch.Type, c) }) {
			continue
		}
		log.Warn("this channel gets no alerts, because no chat is named for them; set target_chat in its settings to a private chat of yours",
			zap.String("channel", ch.ID))
		out = append(out, setupNotice{key: "operator-setup:" + ch.ID + ":no-alert-chat", title: "No alerts on " + ch.ID,
			body: "Alerts and other messages for you alone are no longer sent on " + ch.ID + ", because no chat is named for them there. " +
				"To fix it: set target_chat in the channel's settings to a private chat of yours. " + alertChatMeaning + " Then restart KARMAX."})
	}
	return out
}

// alertChatMeaning is what naming a chat for alerts says.
const alertChatMeaning = "Naming it is your statement that it is private: everybody in that chat reads the alerts."

// sharedAlertNotice is the notice that a chat named for alerts is a group.
func sharedAlertNotice(channel, chat string) setupNotice {
	return setupNotice{key: "operator-setup:" + channel + ":shared-alert-chat:" + chat, title: "No more alerts on " + channel,
		body: "Alerts are no longer sent to " + chat + " on " + channel + ", because it is a group and everybody in it would read them. " +
			"To fix it: set target_chat in the channel's settings to a private chat of yours. Then restart KARMAX."}
}

// AlertChatReport says, for each channel whose alerts go to a named chat,
// where they go.
func AlertChatReport(channels []config.ChannelConfig) []string {
	var out []string
	for _, ch := range channels {
		if !alertsByName(ch) {
			continue
		}
		if chat := strings.TrimSpace(ch.Settings["target_chat"]); chat != "" {
			out = append(out, ch.ID+": alerts go to "+chat+" (target_chat), unless it was seen to be a group. "+alertChatMeaning)
			continue
		}
		if i := slices.IndexFunc(splitCSV(ch.Settings["operator_chats"]), func(c string) bool { return comms.PrivateChat(ch.Type, c) }); i >= 0 {
			out = append(out, ch.ID+": alerts go to "+splitCSV(ch.Settings["operator_chats"])[i]+", a direct chat in operator_chats")
			continue
		}
		out = append(out, ch.ID+": no alerts. Set target_chat in its settings to a private chat of yours. "+alertChatMeaning)
	}
	return out
}

// operatorLinkedOn are the channels where a linked handle makes somebody the
// operator (`karmax people set-operator`).
func operatorLinkedOn(channels []config.ChannelConfig, people *identity.People) map[string]bool {
	out := map[string]bool{}
	hs, err := people.OperatorHandles()
	if err != nil {
		return out
	}
	for _, ch := range channels {
		kind := strings.ToLower(strings.TrimSpace(ch.Type))
		if kind == "webhook" {
			kind += ":" + strings.ToLower(strings.TrimSpace(ch.Settings["preset"]))
		}
		for _, h := range hs {
			if h.Account == ch.ID || h.Account == "" && h.Channel == identity.ChannelKind(kind) {
				out[ch.ID] = true
			}
		}
	}
	return out
}

// setupGroup is the store group of the notices whose fault is not fixed.
const setupGroup = "operator-setup-open"

// tellSetup puts a notice in the app unless the same fault is already told.
// Not mirrored to WhatsApp: that is what may be set up wrong.
func tellSetup(s *store.Store, agentID string, n setupNotice) {
	if _, open, err := s.KVGet(setupGroup, n.key); err == nil && open {
		return
	}
	builtin.PushAppNotificationQuiet(s, agentID, setupKind, n.title, n.body)
	_ = s.KVSet(setupGroup, n.key, n.body, 0)
}

// setupKind is not one of the kinds whose repeats the app holds back: a fault
// that comes back after it was fixed is news.
const setupKind = "setup"

// tellOperatorSetup tells every notice, all there are now, and forgets those
// whose fault is gone, so that one which comes back is told again.
func (rt *KarmaxRuntime) tellOperatorSetup(agentID string, notices []setupNotice) {
	now := map[string]bool{}
	for _, n := range notices {
		now[n.key] = true
		tellSetup(rt.store, agentID, n)
	}
	open, err := rt.store.KVList(setupGroup)
	if err != nil {
		rt.log.Warn("could not read which setup faults are open", zap.Error(err))
		return
	}
	for _, e := range open {
		if e.Key == unknownLIDKey && rt.lidUnknown() {
			continue // seen while running; still so
		}
		if !now[e.Key] {
			_ = rt.store.KVDelete(setupGroup, e.Key)
		}
	}
}

// OpenSetupNotices are the faults in how the operator is set, as of the last
// start and since.
func OpenSetupNotices(s *store.Store) ([]string, error) {
	open, err := s.KVList(setupGroup)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(open))
	for _, e := range open {
		out = append(out, e.Value)
	}
	slices.Sort(out)
	return out, nil
}

const unknownLIDKey = "operator-setup:unknown-whatsapp-id"

// lidUnknown reports that by-sender judging knows the operator on WhatsApp by
// a number alone, so a message under their internal id is a stranger's.
func (rt *KarmaxRuntime) lidUnknown() bool {
	if rt.people.Mode() != identity.ModeOn {
		return false
	}
	numbers, lid, _, err := rt.people.WhatsAppIDs()
	return err == nil && len(numbers) > 0 && !lid
}

// noteWhatsApp learns how WhatsApp addresses the operator, and tells them when
// somebody unknown writes under an internal id that may be theirs: that is
// how a lock-out would look.
func (rt *KarmaxRuntime) noteWhatsApp(evt bus.Event, from identity.Sender) {
	if evt.Kind != bus.EventCommsMessage || from.Unverified || from.Audience != comms.AudienceDM ||
		identity.ChannelKind(from.Channel) != "whatsapp" {
		return
	}
	chat, _ := evt.Payload["channel_id"].(string)
	if err := rt.people.NoteWhatsApp(chat, from.ID); err != nil {
		rt.log.Warn("people: could not record how WhatsApp addresses the operator", zap.Error(err))
	}
	if !strings.HasSuffix(strings.ToLower(from.ID), "@lid") || !rt.lidUnknown() {
		return
	}
	if who, err := rt.people.Resolve(from); err != nil || who.Known {
		return
	}
	at := evt.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	tellSetup(rt.store, evt.AgentID, setupNotice{key: unknownLIDKey, title: "Was that you on WhatsApp?",
		body: "Somebody KARMAX does not know wrote on WhatsApp at " + at.Local().Format("15:04 on 2 January") + " under the internal id " + from.ID +
			". KARMAX knows you there only by your number, so if it was you, you are locked out: your messages are not taken as yours. " +
			"Only if you wrote at that minute yourself, run: karmax people set-operator whatsapp " + from.ID + ". Otherwise do nothing."})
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

// operatorPoster is operatorSender that says who in KARMAX sends, and returns
// the message's id on the channel, "" when it does not say.
func operatorPoster(mgr *comms.Manager, chat string) func(producer, text string) (string, error) {
	id, _ := mgr.FindChannelIDByType("whatsapp")
	if id == "" || chat == "" {
		return nil
	}
	return func(producer, text string) (string, error) {
		_, sent, err := mgr.PostThreadID(comms.WithProducer(context.Background(), producer), id, chat, "", text)
		return sent, err
	}
}
