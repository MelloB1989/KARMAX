package agent

import "github.com/MelloB1989/karmax/internal/bus"

// SetOperatorJudge installs what decides whether a message is the operator's
// from who sent it. It is given the event and the answer the chat gives, and
// returns the answer to act on. Nil leaves it to the chat.
func (a *Agent) SetOperatorJudge(fn func(evt bus.Event, today bool) bool) { a.operatorJudge = fn }

// FromOperator reports whether an event's message is the operator's.
func (a *Agent) FromOperator(evt bus.Event) bool {
	chat, _ := evt.Payload["channel_id"].(string)
	today := a.isFromOperator(chat)
	if a.operatorJudge == nil {
		return today
	}
	return a.operatorJudge(evt, today)
}
