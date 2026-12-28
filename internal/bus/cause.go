package bus

import (
	"maps"
	"sync/atomic"
)

// Cause is who made an event happen, said by whoever publishes it. It travels in
// Meta and never in the payload, which may be a stranger's.
type Cause string

const (
	metaCause   = "cause"
	metaWrapped = "wrapped"

	// CauseOperator: a delivery the operator's own secret vouches for, or
	// something fetched with their own credentials.
	CauseOperator Cause = "operator"
	// CauseMessage: a message in a chat; its sender and its chat decide.
	CauseMessage Cause = "message"
	// CauseSource: KARMAX read it from a service; the chat it names decides,
	// under whatever kind it is published.
	CauseSource Cause = "source"
	// CauseSetter: a timer, a job or a delegation; its payload says who set it.
	CauseSetter Cause = "setter"
	// CauseRecord: KARMAX's own record of something that anybody may have
	// caused. It proves nothing.
	CauseRecord Cause = "record"
	// CauseNobody: anybody could have sent it.
	CauseNobody Cause = "nobody"
)

// Signed is the cause of a delivery: the operator's when a secret of theirs was checked.
func Signed(checked bool) Cause {
	if checked {
		return CauseOperator
	}
	return CauseNobody
}

var causes atomic.Bool

// SayCauses is set with KARMAX_PEOPLE. Off, an event says nothing of its cause,
// and is stored as it was before causes.
func SayCauses(on bool) { causes.Store(on) }

// By is e with who caused it.
func (e Event) By(c Cause) Event {
	if !causes.Load() {
		return e
	}
	return e.with(metaCause, string(c))
}

func (e Event) with(key, value string) Event {
	e.Meta = maps.Clone(e.Meta)
	if e.Meta == nil {
		e.Meta = map[string]string{}
	}
	e.Meta[key] = value
	return e
}

// Cause is what By said, "" for an event from before causes were said.
func (e Event) Cause() Cause { return Cause(e.Meta[metaCause]) }

// Fields of a payload that KARMAX itself writes and believes.
const (
	// PayloadPosted holds the body of a custom webhook, with KARMAX_PEOPLE=on.
	// The name proves nothing, a body may use it: see Wrapped.
	PayloadPosted = "posted"
	// PayloadCause is an event's cause in the trigger of a loop's run.
	PayloadCause = "karmax_cause"
	// PayloadRun is whose a run is that waited (runtime/waiters.go).
	PayloadRun = "karmax_run"
	// PayloadWrapped says in the trigger of a loop's run that the event was Wrapped.
	PayloadWrapped = "karmax_wrapped"
)

var reserved = []string{"event_kind", "event_id", "event_at", "memory_source", "karmax_circle", PayloadCause, PayloadRun, PayloadWrapped,
	PayloadPosted, PayloadSenderVerified, "sender_is_operator", "_webhook", "webhook_id", "job_id", "timer_id",
	"work_item", "work_answers"}

// DropReserved takes out of a payload somebody else wrote what only KARMAX may say.
func DropReserved(payload map[string]any) {
	for _, k := range reserved {
		delete(payload, k)
	}
}

// Wrap marks an event whose body KARMAX put under PayloadPosted itself. The mark
// is in Meta, which no sender writes.
func (e Event) Wrap() Event { return e.with(metaWrapped, "true") }

// Wrapped reports the mark of Wrap.
func (e Event) Wrapped() bool { return e.Meta[metaWrapped] == "true" }

// Unwrap is a wrapped payload for a template or a matcher: the body as if it were
// at the top, under KARMAX's own fields. Nothing in it proves anything, so what
// the body says under KARMAX's own marks is left out.
func Unwrap(payload map[string]any) map[string]any {
	posted, ok := payload[PayloadPosted].(map[string]any)
	if !ok {
		return payload
	}
	out := maps.Clone(posted)
	for _, k := range []string{PayloadCause, PayloadRun, PayloadWrapped} {
		delete(out, k)
	}
	for k, v := range payload {
		if k != PayloadPosted && k != PayloadWrapped {
			out[k] = v
		}
	}
	return out
}

// Posted reports an event that a webhook or a connector took in. Somebody else
// wrote its payload, so what it says of a source or a sender proves nothing.
func Posted(evt Event) bool {
	for _, mark := range []string{"_webhook", "connector", "webhook_id"} {
		if _, ok := evt.Payload[mark]; ok {
			return true
		}
	}
	return false
}
