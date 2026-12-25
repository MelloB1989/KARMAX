package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
)

// Facts about an event that decide where it waits and for how long.

// laneKey names what an event must stay in order with: its conversation on
// its account; else the condition it reports; else the fleet task it is
// about; else the job or timer it is a run of; else nothing but itself.
func laneKey(e bus.Event) string {
	account, _ := e.Payload["account"].(string)
	account = strings.ToLower(strings.TrimSpace(account))
	if c, ok := bus.ConversationOf(e); ok {
		return c.Key() + "|" + account
	}
	if src, ok := sources.FromBusEvent(e); ok && src.Condition != "" {
		return "cond:" + src.Ref() + "|" + src.Condition
	}
	if e.Kind == bus.EventCommsMessage {
		// Logged before messages carried their conversation.
		if id, _ := e.Payload["channel_id"].(string); id != "" {
			return "chat:" + id
		}
	}
	if task := webhookTask(e); task != "" {
		route, _ := e.Payload["route"].(string)
		return "task:" + route + "|" + task
	}
	for key, kind := range map[string]bus.EventKind{"job_id": bus.EventScheduledJob, "timer_id": bus.EventTimerFired} {
		if id, _ := e.Payload[key].(string); id != "" && e.Kind == kind {
			return key + ":" + id
		}
	}
	return "event:" + e.ID
}

// runsAlone reports an event that never shares a turn: each run of a job or a
// timer is its own.
func runsAlone(e bus.Event) bool {
	return e.Kind == bus.EventScheduledJob || e.Kind == bus.EventTimerFired
}

// partyOf is whose words an event carries, where, on which account and with
// what rights. A turn over several events acts with the rights of all of them
// and answers one chat, so only events of one party share it.
func (a *Agent) partyOf(e bus.Event) string {
	account, _ := e.Payload["account"].(string)
	who := a.actingMember(e)
	if e.Kind == bus.EventCommsMessage && (a.InOperatorChat(e) || a.FromOperator(e)) {
		// What the operator may do is lent to the turn, and the chat may hold
		// other people, whoever is taken for the operator there.
		sender, _ := e.Payload["sender_id"].(string)
		if in, ok := comms.InboundFromEvent(e); ok {
			sender = fmt.Sprintf("%s %v", in.From.ID, in.From.Unverified)
		}
		who = "with the operator, " + sender + ", " + who
	}
	parts := []string{chatOf(e), strings.ToLower(strings.TrimSpace(account)), who}
	if c, on := a.turnCircle(e); on {
		parts = append(parts, circleKey(c)) // one turn, one circle
	}
	return strings.Join(parts, "\x00")
}

// circleKey tells circles apart, nobody's from the operator's too, which share
// circle.Circle.Key.
func circleKey(c circle.Circle) string {
	if c.Own() {
		return "own"
	}
	return string(c.Kind) + ":" + c.Conversation
}

func oneCircle(ws []*waiting) bool {
	return !slices.ContainsFunc(ws, func(w *waiting) bool { return w.circle != ws[0].circle })
}

// webhookTask is the task a webhook's body says it is about, as fleetd's do.
func webhookTask(e bus.Event) string {
	body, _ := e.Payload["body"].(string)
	if body = strings.TrimSpace(body); !strings.HasPrefix(body, "{") {
		return ""
	}
	var b struct {
		Task string `json:"task"`
	}
	if json.Unmarshal([]byte(body), &b) != nil {
		return ""
	}
	return strings.TrimSpace(b.Task)
}

// stormKey groups conditions that began on one account of one source: one
// cause often starts many. "" for anything but a condition beginning.
func stormKey(e bus.Event) string {
	src, ok := sources.FromBusEvent(e)
	if !ok || src.Condition == "" || src.Clears || src.Conversation.Valid() {
		return ""
	}
	return strings.ToLower(src.Ref())
}

// Payload keys an edit or a deletion travels in, beside the message's own.
// revision is comms.RevisionKind; revision_of is the original's id.
const (
	payloadRevision   = "revision"
	payloadRevisionOf = "revision_of"
)

// revisionOf is a message's place in its own history.
func revisionOf(e bus.Event) comms.Revision {
	if in, ok := comms.InboundFromEvent(e); ok && in.Revision.Kind != comms.RevisionNew && in.Revision.Kind != "" {
		return in.Revision
	}
	kind, _ := e.Payload[payloadRevision].(string)
	of, _ := e.Payload[payloadRevisionOf].(string)
	switch k := comms.RevisionKind(strings.ToLower(strings.TrimSpace(kind))); k {
	case comms.RevisionEdited, comms.RevisionDeleted:
		return comms.Revision{Kind: k, Of: strings.TrimSpace(of)}
	}
	return comms.Revision{Kind: comms.RevisionNew}
}

// messageID is an event's id within its conversation, which is what a
// revision of it names.
func messageID(e bus.Event) string {
	in, ok := comms.InboundFromEvent(e)
	if !ok {
		return ""
	}
	return in.ID
}

// inChat is a message id with its conversation: a provider may give messages
// in two conversations one id.
func inChat(e bus.Event, id string) string { return chatOf(e) + "\x00" + id }

// isOperatorMessage reports whether the operator wrote this in one of their
// own chats. Nothing without a chat is ever theirs.
func (a *Agent) isOperatorMessage(e bus.Event) bool {
	if e.Kind != bus.EventCommsMessage {
		return false
	}
	return a.InOperatorChat(e) && a.FromOperator(e)
}

// leftToLoops reports a message no turn handles: one the operator did not send
// (see handleTurn, which asks the same).
func (a *Agent) leftToLoops(e bus.Event) bool {
	if e.Kind != bus.EventCommsMessage || a.commsSend == nil {
		return false
	}
	return !a.FromOperator(e)
}

// isHarnessLoop reports a scheduled job run by a coding harness of its own.
func isHarnessLoop(e bus.Event) bool {
	if e.Kind != bus.EventScheduledJob {
		return false
	}
	inner, _ := e.Payload["payload"].(map[string]any)
	h, _ := inner["harness"].(string)
	return strings.TrimSpace(h) != ""
}
